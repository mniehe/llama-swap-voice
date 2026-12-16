//go:build preview

package preview

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

func TestSeedRejectsExistingFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe-123.tmp")
	if err := os.WriteFile(path, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Create(dir, time.Now(), 42)
	if err == nil {
		t.Error("seed accepted a non-empty directory")
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || string(data) != "sentinel" {
		t.Errorf("sentinel = %q, error %v", data, readErr)
	}
}

func TestSeedGuaranteesDurationVariety(t *testing.T) {
	store, err := Create(t.TempDir(), time.Now(), 773)
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := store.List("", 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %d, error %v", len(rows), err)
	}
	if rows[0].Duration == rows[1].Duration {
		t.Fatalf("first two durations are both %v", rows[0].Duration)
	}
}

func TestSeedReproducesContent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	first, err := Create(t.TempDir(), now, 42)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Create(t.TempDir(), now, 42)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := first.List("", 120)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := second.List("", 120)
	if err != nil {
		t.Fatal(err)
	}
	for i := range a {
		if a[i].Duration != b[i].Duration || a[i].Transcript != b[i].Transcript || a[i].Validation != b[i].Validation {
			t.Fatalf("recording %d differs for the same seed", i)
		}
	}
}

func TestSeedCreatesVariedPlayableRecordings(t *testing.T) {
	now := time.Now().UTC()
	store, err := Create(t.TempDir(), now, 42)
	if err != nil {
		t.Fatal(err)
	}
	rows, total, err := store.List("", 200)
	if err != nil {
		t.Fatal(err)
	}
	if total != 120 {
		t.Fatalf("recordings = %d, want 120", total)
	}
	ages, durations, lengths := map[int64]bool{}, map[time.Duration]bool{}, map[int]bool{}
	states := map[recordings.Validation]bool{}
	var nonSpeech, speakers, kept, temporary bool
	for _, row := range rows {
		snapshot, readErr := store.Snapshot(row.ID)
		if readErr != nil {
			t.Fatal(readErr)
		}
		r := snapshot.Recording
		ages[int64(now.Sub(r.At).Hours())] = true
		durations[r.Duration] = true
		lengths[len(r.Transcript)] = true
		states[r.Validation] = true
		nonSpeech = nonSpeech || r.NonSpeech
		speakers = speakers || len(r.Profiles) > 0
		kept = kept || r.Keep
		temporary = temporary || !r.Keep
		file, openErr := store.Audio(r.ID)
		if openErr != nil {
			t.Fatal(openErr)
		}
		buf := make([]byte, 4)
		_, readErr = io.ReadFull(file, buf)
		closeErr := file.Close()
		if readErr != nil || closeErr != nil || string(buf) != "OggS" {
			t.Fatalf("audio %s: header %q read %v close %v", r.ID, buf, readErr, closeErr)
		}
	}
	if len(ages) < 2 || len(durations) < 2 || len(lengths) < 2 || len(states) != 3 || !nonSpeech || !speakers || !kept || !temporary {
		t.Fatalf("insufficient variety: ages %d durations %d lengths %d states %v nonSpeech %v speakers %v kept %v temporary %v", len(ages), len(durations), len(lengths), states, nonSpeech, speakers, kept, temporary)
	}
}
