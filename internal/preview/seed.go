//go:build preview

package preview

import (
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"strings"
	"time"

	"github.com/mniehe/llama-swap-voice/internal/audio"
	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

const recordingCount = 120

// Create fills a newly created, empty directory with synthetic recordings.
func Create(dir string, now time.Time, seedValue int64) (*recordings.Store, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("check seed directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("seed directory is not a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read seed directory: %w", err)
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("seed directory is not empty")
	}
	clock := now.UTC().Truncate(time.Second)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := recordings.Open(dir, func() time.Time { return clock }, log)
	if err != nil {
		return nil, fmt.Errorf("open seed store: %w", err)
	}
	profiles := make([]recordings.Profile, 3)
	for i, name := range []string{"Alex", "Blair", "Casey"} {
		profiles[i], err = store.AddProfile(name)
		if err != nil {
			return nil, fmt.Errorf("add profile: %w", err)
		}
	}
	rng := rand.New(rand.NewSource(seedValue)) //nolint:gosec // Synthetic preview data needs no cryptographic randomness.
	for i := range recordingCount {
		clock = now.UTC().Truncate(time.Second).Add(-time.Duration(i) * time.Hour)
		wav, wavErr := Tone(500+(i%5)*500+rng.Intn(250), 220+rng.Intn(500))
		if wavErr != nil {
			return nil, wavErr
		}
		text := strings.Repeat("Synthetic preview sentence. ", 1+i%8)
		if err = store.Save(wav, "preview", text); err != nil {
			return nil, fmt.Errorf("save synthetic recording: %w", err)
		}
	}
	rows, _, err := store.List("", recordingCount)
	if err != nil {
		return nil, fmt.Errorf("list seeded recordings: %w", err)
	}
	for i := range rows {
		row := &rows[i]
		if i%4 == 0 {
			continue
		}
		snap, snapErr := store.Snapshot(row.ID)
		if snapErr != nil {
			return nil, fmt.Errorf("read seeded recording: %w", snapErr)
		}
		edit := &recordings.Edit{}
		switch i % 4 {
		case 1:
			edit.Verdict = recordings.Accept
			edit.AddSpeakers = []string{profiles[i%len(profiles)].ID}
		case 2:
			edit.Verdict = recordings.Correct
			edit.CorrectText = "A synthetic correction."
		case 3:
			edit.Verdict = recordings.MarkNonSpeech
		}
		if _, err = store.AnnotateIfRevision(row.ID, snap.Revision, edit); err != nil {
			return nil, fmt.Errorf("annotate seeded recording: %w", err)
		}
	}
	store, err = recordings.Open(dir, time.Now, log)
	if err != nil {
		return nil, fmt.Errorf("reopen seeded store: %w", err)
	}
	return store, nil
}

// Tone creates a synthetic WAV at the requested duration and frequency.
func Tone(milliseconds, frequency int) ([]byte, error) {
	const rate = 16000
	samples := rate * milliseconds / 1000
	header, err := audio.WAVHeader(rate, 2, 1, samples*2)
	if err != nil {
		return nil, fmt.Errorf("make WAV header: %w", err)
	}
	wav := make([]byte, len(header)+samples*2)
	copy(wav, header)
	for i := range samples {
		amplitude := 10000 * math.Sin(2*math.Pi*float64(frequency)*float64(i)/rate)
		// The signed sample is encoded in two's-complement PCM.
		binary.LittleEndian.PutUint16(wav[len(header)+2*i:], uint16(int16(amplitude))) //nolint:gosec // The conversion preserves the signed sample bits.
	}
	return wav, nil
}
