//go:build !race

// The race detector skips this: it decodes twenty minutes of the costliest
// Opus mode, which takes seconds here and minutes on two cores under it, and
// the decode runs in one goroutine, so it has no race to find. Short mode
// skips it too.

package audio

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Budgets for one worst-case request, from worstOpusStream. Measured on the
// work host, an AMD EPYC 7532 with 16 cores available, without -race, with
// the heap sampler running.
const (
	// Measured: 14.2-15.1 s for 26,181,836 bytes decoding to 20 minutes, so
	// the budget is about six times that. It must stay below the 2-minute
	// request timeout, which would otherwise cancel a real request before
	// this test noticed the decode had become too slow to finish.
	worstDecodeBudget = 90 * time.Second

	// Fails the test rather than hanging it when the decode never returns.
	worstDecodeDeadline = 5 * time.Minute

	// Measured: peak heap growth 155-166 MiB at GOMAXPROCS from 1 to 16:
	// the upload read whole, the 38 MiB output WAV as it grows, and garbage
	// awaiting collection. The budget is about 1.5 times that. Memory needs
	// less margin than time, because the readings do not move with the
	// host's speed or load.
	worstPeakBudget = 256 << 20

	// Measured: 1,490 MiB allocated, most of it by pion/opus, about 110 KiB
	// per hybrid packet. The budget is about 1.4 times that, for the same
	// reason.
	worstAllocBudget = 2 << 30
)

// One decode is measured for both time and memory, because the worst case
// takes seconds.
func TestNormaliseUpload_WorstCaseOpus_WithinBudgets(t *testing.T) {
	if testing.Short() {
		t.Skip("decodes twenty minutes of the costliest Opus mode")
	}
	stream := worstOpusStream(t)

	var wav []byte
	var err error
	var elapsed time.Duration
	cost := measureMemory(func() {
		start := time.Now()
		wav, err = normaliseBefore(t, stream, worstLimits, worstDecodeDeadline)
		elapsed = time.Since(start)
	})

	require.NoError(t, err)
	samples := (len(wav) - wavHeaderBytes) / sampleBytes
	t.Logf("%d bytes, %d packets: %d samples at 16 kHz in %s; peak heap growth %d MiB, %d MiB allocated",
		len(stream), worstPackets, samples, elapsed, cost.peakGrowth>>20, cost.allocated>>20)
	assert.Greater(t, samples, int((uploadLimitDuration-time.Second)/time.Second)*targetRate, "decoded to the duration limit")
	assert.Less(t, elapsed, worstDecodeBudget, "decode time")
	assert.Less(t, cost.peakGrowth, uint64(worstPeakBudget), "peak heap growth")
	assert.Less(t, cost.allocated, uint64(worstAllocBudget), "bytes allocated")
}
