package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	androidClip       = "android-packet-start.ogg"
	androidHeaders    = 2
	androidAudioPages = 135
	androidPreSkip    = 104
	androidFinalPage  = androidHeaders + androidAudioPages - 1

	androidClipFrames      = (androidAudioPages*opusPacketGranules - androidPreSkip) / opusDecimation
	androidOnePacketFrames = (opusPacketGranules - androidPreSkip) / opusDecimation

	// Below the clip's pre-skip, so a trim to it would leave nothing to play.
	granuleBelowPreSkip = 50
)

// A two-byte Opus packet that decodes to 20 ms. TOC 0xBB is configuration 23
// (CELT-only, fullband, 20 ms frames), mono, frame-count code 3; 0x01 declares
// one constant-bitrate frame with no padding, so that frame is empty.
var shortOpusPacket = []byte{0xBB, 0x01}

// The clip was captured from a OnePlus CPH2655 running Android 16 using
// synthetic speech fed to MediaCodec + MediaMuxer, with no microphone or
// household audio. Its pages stamp each packet's start, from zero, and no page
// carries the end-of-stream flag.

func TestNormaliseUpload_AndroidOpus_IgnoresPageTimestamps(t *testing.T) {
	clip := fixture(t, androidClip)
	want := normalise(t, clip).samples
	require.NotEmpty(t, want)

	tests := map[string]func(index int, page []byte){
		"every page stamped at its end": func(index int, page []byte) {
			if index >= androidHeaders {
				setPageGranule(page, pageGranule(page)+opusPacketGranules)
			}
		},
		"granule zero":      setAudioGranule(androidHeaders+1, 0),
		"granule one short": setAudioGranule(androidHeaders+1, opusPacketGranules-1),
		"granule one over":  setAudioGranule(androidHeaders+1, opusPacketGranules+1),
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, want, normalise(t, editIndexedPages(t, clip, edit)).samples)
		})
	}
}

func TestNormaliseUpload_AndroidOpus_EndStampedFinalPage(t *testing.T) {
	clip := fixture(t, androidClip)
	want := normalise(t, clip).samples
	final := len(rawOggPages(t, clip)) - 1

	tests := map[string]byte{"no EOS flag": 0, "EOS flag": oggLastPage}
	for name, flag := range tests {
		t.Run(name, func(t *testing.T) {
			stamped := editIndexedPages(t, clip, func(index int, page []byte) {
				if index == final {
					setPageGranule(page, pageGranule(page)+opusPacketGranules)
					page[oggFlagsByte] |= flag
				}
			})

			assert.Equal(t, want, normalise(t, stamped).samples)
		})
	}
}

func TestNormaliseUpload_AndroidOpus_EOSOnFinalPage_SameSamples(t *testing.T) {
	clip := fixture(t, androidClip)
	want := normalise(t, clip).samples
	require.Len(t, want, androidClipFrames)

	tests := map[string]uint64{"original granule": 0, "granule one packet later": opusPacketGranules}
	for name, shift := range tests {
		t.Run(name, func(t *testing.T) {
			ended := editIndexedPages(t, clip, func(index int, page []byte) {
				if index == androidFinalPage {
					setPageGranule(page, pageGranule(page)+shift)
					page[oggFlagsByte] |= oggLastPage
				}
			})

			assertSameSamples(t, want, normalise(t, ended).samples)
		})
	}
}

func TestNormaliseUpload_AndroidOpus_OneAudioPage(t *testing.T) {
	pages := rawOggPages(t, fixture(t, androidClip))
	cut := bytes.Join(pages[:androidHeaders+1], nil)

	assert.Len(t, normalise(t, cut).samples, androidOnePacketFrames)
}

// A start-stamped stream whose last page holds more audio than the page
// before it must not lose that audio when it also sets the EOS flag.
func TestNormaliseUpload_OpusStartStampedEOS_KeepsFinalPage(t *testing.T) {
	headers, packets := androidParts(t)
	tests := map[string]struct {
		first []byte
		final [][]byte
		want  int
	}{
		"20 ms then 120 ms": {
			first: shortOpusPacket,
			final: [][]byte{tinyOpusPacket},
			want:  (opusPacketGranules + opusMaxPacketFrames - androidPreSkip) / opusDecimation,
		},
		"one packet then two": {
			first: packets[0],
			final: packets[1:3],
			want:  (3*opusPacketGranules - androidPreSkip) / opusDecimation,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			stream := func(flags byte) []byte {
				out := bytes.Clone(headers)
				out = append(out, oggPageBytes(androidSerial(t), 0, 0, test.first)...)
				return append(out, oggPageBytes(androidSerial(t), flags, opusPacketGranules, test.final...)...)
			}
			want := normalise(t, stream(0)).samples
			require.Len(t, want, test.want)

			assertSameSamples(t, want, normalise(t, stream(oggLastPage)).samples)
		})
	}
}

// RFC 7845 lets a lone EOS page trim from granule zero, but a trim that would
// leave a stream with audio holding nothing after pre-skip keeps the page.
func TestNormaliseUpload_OpusEOSGranuleBelowPreSkip_KeepsPage(t *testing.T) {
	headers, packets := androidParts(t)
	stream := func(flags byte) []byte {
		out := bytes.Clone(headers)
		return append(out, oggPageBytes(androidSerial(t), flags, granuleBelowPreSkip, packets[0])...)
	}
	want := normalise(t, stream(0)).samples
	require.Len(t, want, androidOnePacketFrames)

	assertSameSamples(t, want, normalise(t, stream(oggLastPage)).samples)
}

// A trim must leave at least one 16 kHz sample, three 48 kHz frames past the
// pre-skip; a trim to fewer keeps the whole page.
func TestNormaliseUpload_OpusSinglePageEOS_TrimFloor(t *testing.T) {
	headers, packets := androidParts(t)
	tests := map[string]struct {
		granule uint64
		want    int
	}{
		"below the pre-skip":       {granule: granuleBelowPreSkip, want: androidOnePacketFrames},
		"at the pre-skip":          {granule: androidPreSkip, want: androidOnePacketFrames},
		"one frame past it":        {granule: androidPreSkip + 1, want: androidOnePacketFrames},
		"two frames past it":       {granule: androidPreSkip + 2, want: androidOnePacketFrames},
		"one sample's frames past": {granule: androidPreSkip + opusDecimation, want: 1},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			stream := append(bytes.Clone(headers), oggPageBytes(androidSerial(t), oggLastPage, test.granule, packets[0])...)

			assert.Len(t, normalise(t, stream).samples, test.want)
		})
	}
}

// Ogg reserves -1 for a page with no position, and positions are signed, so a
// granule above math.MaxInt64 is no timestamp and must not drive a trim.
func TestNormaliseUpload_OpusGranuleAboveMaxInt64_KeepsFinalPage(t *testing.T) {
	headers, _ := androidParts(t)
	stream := bytes.Clone(headers)
	stream = append(stream, oggPageBytes(androidSerial(t), 0, noGranule-opusPacketGranules/2, shortOpusPacket)...)
	stream = append(stream, oggPageBytes(androidSerial(t), oggLastPage, noGranule, tinyOpusPacket)...)

	assert.Len(t, normalise(t, stream).samples, (opusPacketGranules+opusMaxPacketFrames-androidPreSkip)/opusDecimation)
}

// A start-stamped stream with a nonzero origin can carry stamps that also fit
// the standard end-stamped reading: here 960 and 1920 on two 20 ms pages, then
// 2880 on a 120 ms EOS page. The two readings cannot be told apart, and the
// standard one, RFC 7845's, is chosen: the final page is trimmed to 960 frames.
func TestNormaliseUpload_OpusAmbiguousTimeline_TrimsAsStandard(t *testing.T) {
	headers, _ := androidParts(t)
	stream := bytes.Clone(headers)
	stream = append(stream, oggPageBytes(androidSerial(t), 0, opusPacketGranules, shortOpusPacket)...)
	stream = append(stream, oggPageBytes(androidSerial(t), 0, 2*opusPacketGranules, shortOpusPacket)...)
	stream = append(stream, oggPageBytes(androidSerial(t), oggLastPage, 3*opusPacketGranules, tinyOpusPacket)...)

	assert.Len(t, normalise(t, stream).samples, (3*opusPacketGranules-androidPreSkip)/opusDecimation)
}

func TestNormaliseUpload_OpusSinglePageEOS_TrimsFromZero(t *testing.T) {
	const granule = androidPreSkip + opusPacketGranules/2
	headers, packets := androidParts(t)
	stream := append(bytes.Clone(headers), oggPageBytes(androidSerial(t), oggLastPage, granule, packets[0])...)

	assert.Len(t, normalise(t, stream).samples, (granule-androidPreSkip)/opusDecimation)
}

// androidParts returns the clip's header pages and its audio packets, one per
// page.
func androidParts(t *testing.T) (headers []byte, packets [][]byte) {
	t.Helper()

	pages := rawOggPages(t, fixture(t, androidClip))
	for _, page := range pages[androidHeaders:] {
		lacingEnd := oggHeaderBytes + int(page[oggSegmentCountByte])
		packets = append(packets, page[lacingEnd:])
	}

	return bytes.Join(pages[:androidHeaders], nil), packets
}

// assertSameSamples checks the length first, so a mismatch reports two
// counts rather than two arrays of samples.
func assertSameSamples(t *testing.T, want, got []int16) {
	t.Helper()

	require.Len(t, got, len(want))
	assert.Equal(t, want, got)
}

func androidSerial(t *testing.T) uint32 {
	t.Helper()

	return binary.LittleEndian.Uint32(fixture(t, androidClip)[oggSerialOffset:])
}

func TestNormaliseUpload_AndroidOpus_OtherVendorSameSamples(t *testing.T) {
	clip := fixture(t, androidClip)
	vendor := []byte("libopus")
	other := []byte("testenc")
	require.Len(t, other, len(vendor))
	retagged := editIndexedPages(t, clip, func(index int, page []byte) {
		if index != 1 {
			return
		}
		at := bytes.Index(page, vendor)
		require.GreaterOrEqual(t, at, 0, "OpusTags page lacks the vendor string")
		copy(page[at:], other)
	})
	require.NotEqual(t, clip, retagged)

	assert.Equal(t, normalise(t, clip).samples, normalise(t, retagged).samples)
}

func TestNormaliseUpload_AndroidOpus_OverLimit_TooLong(t *testing.T) {
	_, err := NormaliseUpload(t.Context(), bytes.NewReader(fixture(t, androidClip)), Limits{MaxDuration: time.Second})

	require.ErrorIs(t, err, ErrTooLong)
}

func setAudioGranule(target int, granule uint64) func(index int, page []byte) {
	return func(index int, page []byte) {
		if index == target {
			setPageGranule(page, granule)
		}
	}
}
