package audio

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	androidClip      = "android-packet-start.ogg"
	androidHeaders   = 2
	opusPacketFrames = 960 // 20 ms at 48 kHz
)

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
				setPageGranule(page, pageGranule(page)+opusPacketFrames)
			}
		},
		"granule zero":      setAudioGranule(androidHeaders+1, 0),
		"granule one short": setAudioGranule(androidHeaders+1, opusPacketFrames-1),
		"granule one over":  setAudioGranule(androidHeaders+1, opusPacketFrames+1),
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
					setPageGranule(page, pageGranule(page)+opusPacketFrames)
					page[oggFlagsByte] |= flag
				}
			})

			assert.Equal(t, want, normalise(t, stamped).samples)
		})
	}
}

func TestNormaliseUpload_AndroidOpus_OneAudioPage(t *testing.T) {
	pages := rawOggPages(t, fixture(t, androidClip))
	cut := bytes.Join(pages[:androidHeaders+1], nil)

	assert.NotEmpty(t, normalise(t, cut).samples)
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
