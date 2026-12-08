package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/pion/opus"
	"github.com/stretchr/testify/require"
)

const (
	fuzzDuration      = 10 * time.Second
	fuzzExecTimeout   = 5 * time.Second
	packetLengthBytes = 2
	seedPacketCount   = 12

	// Per pion/opus call. Measured on the work host, an AMD EPYC 7532 with 16
	// cores available, without -race: 1.2 ms and 104 KiB on average, single
	// calls up to 3.6 ms, for the costliest seed, twelve 218-byte hybrid
	// fullband stereo frames, decoded to 48 kHz stereo. Twelve 1,275-byte
	// frames cost the same time within noise and allocate less. The heap
	// metric counts small objects a span at a time, so one reading can be
	// off by a few hundred KiB.
	packetDecodeBudget = 250 * time.Millisecond
	packetAllocBudget  = 4 << 20
)

var (
	fuzzLimits     = Limits{MaxDuration: fuzzDuration}
	opusRates      = []int{8000, 12000, 16000, 24000, opusRate}
	opusChannels   = []int{1, maxChannels}
	fuzzSeedFiles  = []string{"speech.wav", "speech.opus", "speech-stereo.opus", "android-packet-start.ogg", "speech.mp3", "speech.m4a"}
	opusSeedFiles  = []string{"speech.opus", "speech-stereo.opus"}
	typedAudioErrs = []error{ErrUnsupported, ErrCorrupt, ErrTooLong}
)

func FuzzNormaliseUpload(f *testing.F) {
	for _, name := range fuzzSeedFiles {
		f.Add(fixture(f, name))
	}
	f.Add([]byte(panickingMP3))

	f.Fuzz(func(t *testing.T, data []byte) {
		requireNormalised(t, data)

		// A mutated Ogg page almost never keeps a valid checksum, so without
		// this pass the fuzzer stops at the CRC and never reaches the decoder.
		if bytes.HasPrefix(data, []byte(oggMagic)) {
			requireNormalised(t, repairOggChecksums(data))
		}
	})
}

func requireNormalised(t *testing.T, data []byte) {
	t.Helper()

	wav, err := normaliseWithin(t, data)
	if err != nil {
		requireTypedError(t, err)
		return
	}

	out := parseOutput(t, wav)
	require.Equal(t, uint32(targetRate), out.rate)
	require.Equal(t, uint16(targetChannels), out.channels)
	require.LessOrEqual(t, len(out.samples), int(fuzzDuration/time.Second)*targetRate+kernelTaps)
}

// repairOggChecksums returns a copy of data with the checksum of every whole
// leading Ogg page recomputed, up to the first page that does not parse.
func repairOggChecksums(data []byte) []byte {
	repaired := bytes.Clone(data)
	for rest := repaired; ; {
		size, ok := oggPageSize(rest)
		if !ok {
			return repaired
		}

		binary.LittleEndian.PutUint32(rest[oggChecksumOffset:], oggChecksum(rest[:size]))
		rest = rest[size:]
	}
}

type normalised struct {
	wav []byte
	err error
}

// The fuzzer has no per-input timeout, so a decoder that never returns would
// otherwise stall every worker without saving the input that caused it.
func normaliseWithin(t *testing.T, data []byte) ([]byte, error) {
	t.Helper()

	return normaliseBefore(t, data, fuzzLimits, fuzzExecTimeout)
}

// normaliseBefore runs NormaliseUpload and fails the test, naming the
// deadline, if it has not returned by then, rather than leaving a hang to the
// package timeout.
func normaliseBefore(t *testing.T, data []byte, limits Limits, deadline time.Duration) ([]byte, error) {
	t.Helper()

	done := make(chan normalised, 1)
	go func() {
		wav, err := NormaliseUpload(t.Context(), bytes.NewReader(data), limits)
		done <- normalised{wav: wav, err: err}
	}()

	select {
	case result := <-done:
		return result.wav, result.err
	case <-time.After(deadline):
		t.Fatalf("NormaliseUpload of %d bytes did not return within %s", len(data), deadline)
		return nil, nil
	}
}

func requireTypedError(t *testing.T, err error) {
	t.Helper()

	for _, typed := range typedAudioErrs {
		if errors.Is(err, typed) {
			return
		}
	}

	t.Fatalf("NormaliseUpload returned an untyped error: %v", err)
}

// FuzzOpusPacket feeds pion/opus raw packets at every output layout, the
// coverage its own Ogg-wrapped fuzzer leaves out. The input is a run of
// packets, each prefixed with its length, so state carries between them.
func FuzzOpusPacket(f *testing.F) {
	for _, name := range opusSeedFiles {
		packets := fixturePackets(f, name)
		f.Add(joinPackets(packets))
		f.Add(packets[0])
	}
	for _, packet := range costlyPackets() {
		f.Add(joinPackets([][]byte{packet}))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		packets := splitPackets(data)
		for _, rate := range opusRates {
			for _, channels := range opusChannels {
				decodePackets(t, rate, channels, packets)
			}
		}
	})
}

// decodePackets also bounds each call's time and allocation, because Go
// cannot interrupt a decode in progress and no context check runs inside a
// pion/opus call. The bounds catch a call that returns too slowly or
// allocates too much; a call that never returns shows only as the test or
// fuzz timeout.
func decodePackets(t *testing.T, rate, channels int, packets [][]byte) {
	decoder, err := opus.NewDecoderWithOutput(rate, channels)
	require.NoError(t, err)

	out := make([]float32, opusMaxPacketFrames*channels)
	for _, packet := range packets {
		allocsBefore := readMetric(heapAllocsMetric)
		start := time.Now()
		frames, err := decoder.DecodeToFloat32(packet, out)
		elapsed := time.Since(start)
		allocated := readMetric(heapAllocsMetric) - allocsBefore

		require.Less(t, elapsed, packetDecodeBudget, "decoding a %d-byte packet at %d Hz, %d channels", len(packet), rate, channels)
		require.Less(t, allocated, uint64(packetAllocBudget), "decoding a %d-byte packet at %d Hz, %d channels", len(packet), rate, channels)
		if err != nil {
			continue
		}
		require.LessOrEqual(t, frames*channels, len(out))
	}
}

// costlyPackets are the packets that cost pion/opus most: per second of
// audio, per call, and per byte of input.
func costlyPackets() [][]byte {
	const (
		celtFullband2500us = 28
		celtMaxFrames      = 48
		celtMaxFrameBytes  = 1275
		costlyFrameBytes   = 218
	)

	costliest := append([]byte{costliestTOC, costliestFrames}, noise(costliestFrames*costlyFrameBytes)...)
	largest := append([]byte{celtFullband2500us<<tocConfigShift | tocStereo | tocCode3, celtMaxFrames}, noise(celtMaxFrames*celtMaxFrameBytes)...)
	emptyFrames := []byte{costliestTOC, costliestFrames}

	return [][]byte{costliest, largest, emptyFrames}
}

func fixturePackets(t testing.TB, name string) [][]byte {
	t.Helper()

	reader := newOggReader(fixture(t, name))
	var packets [][]byte
	for len(packets) < seedPacketCount+2 {
		page, err := reader.nextPage()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		packets = append(packets, page.packets...)
	}

	return packets[2:]
}

func joinPackets(packets [][]byte) []byte {
	var data []byte
	for _, packet := range packets {
		data = le16(data, len(packet))
		data = append(data, packet...)
	}

	return data
}

func splitPackets(data []byte) [][]byte {
	var packets [][]byte
	for len(data) >= packetLengthBytes {
		size := int(binary.LittleEndian.Uint16(data))
		data = data[packetLengthBytes:]
		size = min(size, len(data))
		packets = append(packets, data[:size])
		data = data[size:]
	}

	return packets
}
