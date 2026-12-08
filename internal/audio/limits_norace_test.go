//go:build !race

// The race detector skips these: each decodes twenty minutes of the costliest
// Opus mode, which takes seconds here and minutes on two cores under it, and
// the decode runs in one goroutine, so it has no race to find. Short mode
// skips them too.

package audio

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Budgets for one worst-case request, from worstOpusStream. Measured on the
// work host, an AMD EPYC 7532 with 16 cores available, without -race.
const (
	// Measured: 14.3-15.1 s for 26,181,836 bytes decoding to 20 minutes.
	// Ten times that is past the 2-minute request timeout, which cancels a
	// real request first; this budget catches a tenfold regression.
	worstDecodeBudget = 150 * time.Second

	// Measured: peak heap growth 166 MiB: the upload read whole, the 38 MiB
	// output WAV as it grows, and garbage awaiting collection.
	worstPeakBudget = 256 << 20

	// Measured: 1,490 MiB allocated, most of it by pion/opus, about 110 KiB
	// per hybrid packet.
	worstAllocBudget = 2 << 30
)

func TestNormaliseUpload_WorstCaseOpus_DecodesWithinBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("decodes twenty minutes of the costliest Opus mode")
	}
	stream := worstOpusStream(t)

	start := time.Now()
	wav, err := NormaliseUpload(t.Context(), bytes.NewReader(stream), worstLimits)
	elapsed := time.Since(start)

	require.NoError(t, err)
	samples := (len(wav) - wavHeaderBytes) / sampleBytes
	t.Logf("%d bytes, %d packets: %d samples at 16 kHz in %s", len(stream), worstPackets, samples, elapsed)
	assert.Greater(t, samples, int((uploadLimitDuration-time.Second)/time.Second)*targetRate, "decoded to the duration limit")
	assert.Less(t, elapsed, worstDecodeBudget)
}

func TestNormaliseUpload_WorstCaseOpus_MemoryWithinBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("decodes twenty minutes of the costliest Opus mode")
	}
	stream := worstOpusStream(t)

	var err error
	cost := measureMemory(func() {
		_, err = NormaliseUpload(t.Context(), bytes.NewReader(stream), worstLimits)
	})

	require.NoError(t, err)
	t.Logf("%d bytes: peak heap growth %d MiB, %d MiB allocated", len(stream), cost.peakGrowth>>20, cost.allocated>>20)
	assert.Less(t, cost.peakGrowth, uint64(worstPeakBudget))
	assert.Less(t, cost.allocated, uint64(worstAllocBudget))
}
