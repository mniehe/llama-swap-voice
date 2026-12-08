package audio

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Captured from a OnePlus CPH2655 running Android 16 using synthetic speech
// fed to MediaCodec + MediaMuxer. No microphone or household audio was used.
func TestAndroidPacketStartGranules(t *testing.T) {
	clip := fixture(t, "android-packet-start.ogg")
	const packetFrames = 960 // 20 ms at 48 kHz
	page := 0
	standard := editOggPages(t, clip, func(p []byte) {
		if page >= 2 {
			setPageGranule(p, pageGranule(p)+packetFrames)
		}
		page++
	})
	want := normalise(t, standard).samples
	require.NotEmpty(t, want)
	require.Equal(t, want, normalise(t, clip).samples)

	for _, bad := range []uint64{0, packetFrames - 1, packetFrames + 1} {
		page = 0
		broken := editOggPages(t, clip, func(p []byte) {
			if page == 3 {
				setPageGranule(p, bad)
			}
			page++
		})
		_, err := NormaliseUpload(t.Context(), bytes.NewReader(broken), limits)
		require.ErrorIs(t, err, ErrCorrupt)
	}
	_, err := NormaliseUpload(t.Context(), bytes.NewReader(clip), Limits{MaxDuration: time.Second})
	require.ErrorIs(t, err, ErrTooLong)
}
