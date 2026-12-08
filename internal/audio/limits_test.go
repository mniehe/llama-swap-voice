package audio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"runtime"
	"runtime/metrics"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The limits a transcription upload meets before it reaches this package.
// They mirror maxUploadBytes in internal/pipeline/pipeline.go and
// maxAudioMinutes in internal/pipeline/transcribe.go and must change with
// them, or these tests stop measuring the worst case the service accepts.
const (
	uploadLimitBytes    = 25 << 20
	uploadLimitDuration = 20 * time.Minute
)

// The costliest packet pion/opus decodes: TOC config 14 (hybrid fullband,
// 10 ms frames), stereo, code 3 with twelve frames, which is 120 ms. Of the
// 32 configs in mono and stereo with random payload, it measured slowest per
// second of audio, 9.7 ms against 6.9 ms for CELT fullband stereo.
const (
	hybridFullband10ms = 14
	tocConfigShift     = 3
	tocStereo          = 0x04
	tocCode3           = 0x03
	costliestTOC       = hybridFullband10ms<<tocConfigShift | tocStereo | tocCode3
	costliestFrames    = 12
	code3HeaderBytes   = 2

	// Packets of 120 ms that fill the duration limit exactly: 10,000.
	worstPackets = int(uploadLimitDuration / (opusMaxPacketFrames * time.Second / opusRate))
)

// Budgets for the cancellation and packetless-flood tests. Measured on the
// work host, an AMD EPYC 7532 with 16 cores available, without -race.
const (
	// Long enough that decoding is under way, far short of the whole decode.
	cancelAfter = 200 * time.Millisecond

	// Measured: 0.16-0.72 ms from cancel to return, 67 ms under -race. The
	// whole decode takes about 15 s, so ignoring the cancel cannot pass.
	cancelBudget = 2 * time.Second

	// Fails the test rather than hanging it when cancellation is ignored.
	cancelDeadline = time.Minute

	// Measured: 970,903 empty pages in 25 MiB rejected in 0.15 s, 1.3 s
	// under -race.
	packetlessFloodBudget = 15 * time.Second

	// Fails the test rather than hanging it when the flood never returns.
	packetlessFloodDeadline = time.Minute

	// Measured: 353,784 bytes allocated beyond reading the upload, the same
	// for any number of pages, so the budget is about three times that.
	// Memory needs less margin than time: the readings do not depend on the
	// host's speed or load. The regression it catches is one allocation per
	// page; even eight bytes each would add 7.4 MiB.
	packetlessFloodAllocBudget = 1 << 20
)

const (
	heapObjectsMetric  = "/memory/classes/heap/objects:bytes"
	heapAllocsMetric   = "/gc/heap/allocs:bytes"
	heapSampleInterval = time.Millisecond
)

var worstLimits = Limits{MaxDuration: uploadLimitDuration}

// worstOpusStream builds the costliest Ogg Opus upload the limits allow:
// stereo headers, then worstPackets of costliestTOC with deterministic noise
// as payload, each frame as large as keeps the stream within
// uploadLimitBytes. Granule positions stay 0, so the timeline is never
// trusted and nothing is trimmed.
func worstOpusStream(t *testing.T) []byte {
	t.Helper()

	stream := stereoHeaderPages(t)
	payloadBytes := costliestFrames * worstFrameBytes(len(stream))
	payload := noise(worstPackets * payloadBytes)

	packets := make([][]byte, worstPackets)
	for index := range packets {
		packet := make([]byte, 0, code3HeaderBytes+payloadBytes)
		packet = append(packet, costliestTOC, costliestFrames)
		packets[index] = append(packet, payload[index*payloadBytes:(index+1)*payloadBytes]...)
	}

	stream = append(stream, oggPagesOf(packets)...)
	require.LessOrEqual(t, len(stream), uploadLimitBytes)

	return stream
}

func stereoHeaderPages(t *testing.T) []byte {
	t.Helper()

	return editIndexedPages(t, opusHeaderPages(), func(index int, page []byte) {
		if index == 0 {
			page[oggHeaderBytes+1+opusChannelsByte] = maxChannels
		}
	})
}

// worstFrameBytes returns the largest frame size whose stream, paged the way
// oggPagesOf pages it, fits the upload limit after the headers.
func worstFrameBytes(headerBytes int) int {
	frameBytes := (uploadLimitBytes/worstPackets - code3HeaderBytes) / costliestFrames
	for headerBytes+pagedBytes(code3HeaderBytes+costliestFrames*frameBytes) > uploadLimitBytes {
		frameBytes--
	}

	return frameBytes
}

func pagedBytes(packetBytes int) int {
	segments := packetBytes/oggLacingContinue + 1
	perPage := maxPageSegments / segments
	pages := (worstPackets + perPage - 1) / perPage

	return pages*oggHeaderBytes + worstPackets*(segments+packetBytes)
}

// oggPagesOf packs packets, in order, onto as few pages as the 255-segment
// table allows.
func oggPagesOf(packets [][]byte) []byte {
	var stream []byte
	for len(packets) > 0 {
		count, segments := 0, 0
		for count < len(packets) && segments+lacingSegments(packets[count]) <= maxPageSegments {
			segments += lacingSegments(packets[count])
			count++
		}

		stream = append(stream, oggPageBytes(testSerial, 0, 0, packets[:count]...)...)
		packets = packets[count:]
	}

	return stream
}

func lacingSegments(packet []byte) int {
	return len(packet)/oggLacingContinue + 1
}

// noise returns size bytes of SHA-256 in counter mode: random to the decoder,
// the same on every run.
func noise(size int) []byte {
	out := make([]byte, 0, size+sha256.Size)
	var counter [8]byte
	for index := uint64(0); len(out) < size; index++ {
		binary.LittleEndian.PutUint64(counter[:], index)
		sum := sha256.Sum256(counter[:])
		out = append(out, sum[:]...)
	}

	return out[:size]
}

type memoryCost struct {
	peakGrowth uint64
	allocated  uint64
}

// measureMemory reports how far the heap's object bytes rose above where
// they stood after a collection, sampled every heapSampleInterval, and the
// bytes allocated, while call runs. Garbage not yet collected counts towards
// the peak, as it does towards the process's memory.
func measureMemory(call func()) memoryCost {
	runtime.GC()
	baseline := readMetric(heapObjectsMetric)
	allocsBefore := readMetric(heapAllocsMetric)

	stop := make(chan struct{})
	peak := make(chan uint64, 1)
	go samplePeak(stop, peak)

	// The deferred close stops the sampler even when call fails the test.
	func() {
		defer close(stop)
		call()
	}()
	highest := <-peak

	return memoryCost{
		peakGrowth: highest - min(baseline, highest),
		allocated:  readMetric(heapAllocsMetric) - allocsBefore,
	}
}

func samplePeak(stop <-chan struct{}, peak chan<- uint64) {
	ticker := time.NewTicker(heapSampleInterval)
	defer ticker.Stop()

	var highest uint64
	for {
		highest = max(highest, readMetric(heapObjectsMetric))
		select {
		case <-stop:
			peak <- max(highest, readMetric(heapObjectsMetric))
			return
		case <-ticker.C:
		}
	}
}

func readMetric(name string) uint64 {
	sample := []metrics.Sample{{Name: name}}
	metrics.Read(sample)

	return sample[0].Value.Uint64()
}

func TestNormaliseUpload_WorstCaseOpusCancelled_ReturnsPromptly(t *testing.T) {
	stream := worstOpusStream(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	result := make(chan error, 1)
	go func() {
		_, err := NormaliseUpload(ctx, bytes.NewReader(stream), worstLimits)
		result <- err
	}()

	time.Sleep(cancelAfter)
	cancel()
	cancelled := time.Now()

	select {
	case err := <-result:
		latency := time.Since(cancelled)
		t.Logf("returned %s after cancel", latency)
		require.ErrorIs(t, err, context.Canceled)
		assert.Less(t, latency, cancelBudget)
	case <-time.After(cancelDeadline):
		t.Fatalf("NormaliseUpload ignored cancellation for %s", cancelDeadline)
	}
}

func TestNormaliseUpload_PacketlessPageFlood_FastAndFlat(t *testing.T) {
	page := oggRawPage(testSerial, 0, noGranule, nil, nil)
	flood := make([]byte, 0, uploadLimitBytes)
	flood = append(flood, opusHeaderPages()...)
	for len(flood)+len(page) <= uploadLimitBytes {
		flood = append(flood, page...)
	}
	control := make([]byte, len(flood))

	var err, controlErr error
	var elapsed time.Duration
	decoding := allocatedBy(func() {
		start := time.Now()
		_, err = normaliseBefore(t, flood, worstLimits, packetlessFloodDeadline)
		elapsed = time.Since(start)
	})
	reading := allocatedBy(func() {
		_, controlErr = normaliseBefore(t, control, worstLimits, packetlessFloodDeadline)
	})
	extra := decoding - min(decoding, reading)
	t.Logf("%d bytes, %d empty pages: %s, %d bytes allocated beyond reading", len(flood), len(flood)/len(page), elapsed, extra)

	require.ErrorIs(t, controlErr, ErrUnsupported)
	require.ErrorIs(t, err, ErrCorrupt)
	assert.Contains(t, err.Error(), noAudioText)
	assert.Less(t, elapsed, packetlessFloodBudget)
	assert.Less(t, extra, uint64(packetlessFloodAllocBudget), "bytes allocated beyond reading the upload")
}
