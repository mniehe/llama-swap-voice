package recordings

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mniehe/llama-swap-voice/internal/database"
)

const (
	quotaIncoming = "i"
	quotaProfile  = "p"
	quotaRevision = "r"

	// quotaRowBytes is what a row of quotaRecording takes besides its audio:
	// 16 bytes of text, four integers and keep.
	quotaRowBytes = 16 + 4*8 + 1
	// quotaSpeakerBytes is one assignment of quotaProfile: two ids of a byte
	// and the position. The profile's own row takes as much.
	quotaSpeakerBytes = 1 + 1 + 8
)

var quotaTime = time.Date(2026, time.December, 29, 15, 30, 0, 0, time.UTC)

// quotaEntry is a recording that counts exactly bytes toward the quota, its
// speaker assignment included.
type quotaEntry struct {
	id      string
	at      time.Time
	keep    bool
	speaker bool
	bytes   int64
}

func quotaRecording(entry *quotaEntry) database.InsertRecordingParams {
	audioBytes := entry.bytes - quotaRowBytes
	if entry.speaker {
		audioBytes -= quotaSpeakerBytes
	}
	return database.InsertRecordingParams{
		ID:         entry.id,
		AtSeconds:  entry.at.Unix(),
		AtNanos:    int64(entry.at.Nanosecond()),
		Source:     "http",
		Validation: "unverified",
		Keep:       entry.keep,
		Revision:   quotaRevision,
		AudioBytes: audioBytes,
	}
}

func openQuotaDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "voice.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close(context.Background())) })
	return db
}

func inQuotaTx(t *testing.T, db *database.DB, fn func(ctx context.Context, q *database.Queries) error) {
	t.Helper()
	require.NoError(t, db.WithTx(t.Context(), func(q *database.Queries) error { return fn(t.Context(), q) }))
}

func insertQuotaEntries(ctx context.Context, q *database.Queries, entries ...quotaEntry) error {
	var errs []error
	for i := range entries {
		errs = append(errs, q.InsertRecording(ctx, quotaRecording(&entries[i])))
		if entries[i].speaker {
			errs = append(errs, q.InsertSpeaker(ctx, database.InsertSpeakerParams{RecordingID: entries[i].id, ProfileID: quotaProfile}))
		}
	}
	return errors.Join(errs...)
}

// measureDataset reads the size facts as a caller does, in the transaction
// that changes the data.
func measureDataset(ctx context.Context, q *database.Queries, unreclaimed int64) (*dataset, error) {
	sizes, sizesErr := q.ListRecordingSizes(ctx)
	profileBytes, profilesErr := q.SumProfileBytes(ctx)

	measured := &dataset{profileBytes: profileBytes, unreclaimedBytes: unreclaimed}
	for i := range sizes {
		measured.recordings = append(measured.recordings, recordingSize(sizes[i]))
	}
	return measured, errors.Join(sizesErr, profilesErr)
}

// Every free text holds a two-byte character and a NUL, so a count of
// characters, or one that stops at the NUL, comes out short.
func TestDatasetTotal_SharedProfileAndNULTexts_CountsEveryStoredByteOnce(t *testing.T) {
	const unreclaimed = 1000
	db := openQuotaDB(t)
	first := database.InsertRecordingParams{
		ID: "é\x00first", AtSeconds: quotaTime.Unix(), AtNanos: 1, DurationMs: 2140, Source: "é\x00http", Transcript: "é\x00Turn on the light.",
		Validation: "corrected", CorrectText: "é\x00Turn off the light.", Keep: true, Revision: "é\x00revision", AudioBytes: 8560,
	}
	second := first
	second.ID, second.Keep, second.AudioBytes = "é\x00second", false, 4280
	shared := database.InsertProfileParams{ID: "é\x00shared", Name: "é\x00Anna"}
	other := database.InsertProfileParams{ID: "é\x00other", Name: "é\x00Ben"}

	var got int64
	inQuotaTx(t, db, func(ctx context.Context, q *database.Queries) error {
		require.NoError(t, errors.Join(
			q.InsertRecording(ctx, first), q.InsertRecording(ctx, second),
			q.InsertProfile(ctx, shared), q.InsertProfile(ctx, other),
			q.InsertSpeaker(ctx, database.InsertSpeakerParams{RecordingID: first.ID, ProfileID: shared.ID}),
			q.InsertSpeaker(ctx, database.InsertSpeakerParams{RecordingID: first.ID, Position: 1, ProfileID: other.ID}),
			q.InsertSpeaker(ctx, database.InsertSpeakerParams{RecordingID: second.ID, ProfileID: shared.ID}),
		))
		measured, err := measureDataset(ctx, q, unreclaimed)
		require.NoError(t, err)
		got, err = measured.total()
		return err
	})

	want := unreclaimed
	for _, recording := range []*database.InsertRecordingParams{&first, &second} {
		want += int(recording.AudioBytes) + 4*8 + 1
		want += len(recording.ID) + len(recording.Source) + len(recording.Transcript) +
			len(recording.Validation) + len(recording.CorrectText) + len(recording.Revision)
		want += len(recording.ID) + len(shared.ID) + 8
	}
	want += len(first.ID) + len(other.ID) + 8
	want += len(shared.ID) + len(shared.Name) + 8 + len(other.ID) + len(other.Name) + 8
	assert.EqualValues(t, want, got)
}

func TestPlanAdmission_StoredDataset_PicksFewestOldestTemporary(t *testing.T) {
	tests := map[string]struct {
		stored      []quotaEntry
		incoming    int64
		unreclaimed int64
		want        []string
	}{
		"exactly at the cap": {
			stored:   []quotaEntry{{id: "a", bytes: maxStoreBytes - 100}},
			incoming: 100,
		},
		"one byte past the cap": {
			stored:   []quotaEntry{{id: "a", bytes: 100}, {id: "b", at: quotaTime.Add(time.Second), bytes: maxStoreBytes - 200}},
			incoming: 101,
			want:     []string{"a"},
		},
		// The incoming recording is older than most, as after a clock change.
		"seconds then nanoseconds then id": {
			stored: []quotaEntry{
				{id: "e", at: quotaTime.Add(time.Second), bytes: maxStoreBytes - 200},
				{id: "a", at: quotaTime.Add(time.Nanosecond), bytes: 100},
				{id: "c", at: quotaTime, bytes: 100},
				{id: "b", at: quotaTime, bytes: 100},
				{id: "z", at: quotaTime.Add(-time.Nanosecond), bytes: 100},
				{id: "k", at: quotaTime.Add(-time.Hour), keep: true, bytes: 100},
			},
			incoming: 100,
			want:     []string{"z", "b", "c", "a"},
		},
		"kept leaves exactly enough": {
			stored:   []quotaEntry{{id: "k", keep: true, bytes: maxStoreBytes - 100}, {id: "a", bytes: 100}},
			incoming: 100,
			want:     []string{"a"},
		},
		"assignments go with their recording": {
			stored:   []quotaEntry{{id: "a", speaker: true, bytes: 100}, {id: "b", at: quotaTime.Add(time.Second), bytes: maxStoreBytes - 200}},
			incoming: 200,
			want:     []string{"a"},
		},
		"unreclaimed files count": {
			stored:      []quotaEntry{{id: "a", bytes: 100}},
			incoming:    100,
			unreclaimed: maxStoreBytes - 199,
			want:        []string{"a"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			victims, err := planStored(t, tt.stored, tt.incoming, tt.unreclaimed, quotaIncoming)

			require.NoError(t, err)
			assert.Equal(t, tt.want, victims)
		})
	}
}

func TestPlanAdmission_CannotAdmit_ReturnsNoVictims(t *testing.T) {
	temporary := quotaEntry{id: "a", bytes: 100}
	tests := map[string]struct {
		stored      []quotaEntry
		incoming    int64
		unreclaimed int64
		incomingID  string
		full        bool
	}{
		"kept leaves a byte too little": {
			stored:   []quotaEntry{temporary, {id: "k", keep: true, bytes: maxStoreBytes - 100}},
			incoming: 101, incomingID: quotaIncoming, full: true,
		},
		"unreclaimed leaves a byte too little": {
			stored:   []quotaEntry{temporary},
			incoming: 100, unreclaimed: maxStoreBytes - 99, incomingID: quotaIncoming, full: true,
		},
		"incoming alone is too large": {
			stored:   []quotaEntry{temporary},
			incoming: maxStoreBytes + 1, incomingID: quotaIncoming, full: true,
		},
		"sizes overflow": {
			stored:   []quotaEntry{temporary, {id: "b", bytes: math.MaxInt64}},
			incoming: 100, incomingID: quotaIncoming,
		},
		"negative size": {
			stored:   []quotaEntry{temporary},
			incoming: maxStoreBytes, unreclaimed: -1, incomingID: quotaIncoming,
		},
		"incoming not stored": {
			stored:   []quotaEntry{temporary},
			incoming: maxStoreBytes, incomingID: "missing",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			victims, err := planStored(t, tt.stored, tt.incoming, tt.unreclaimed, tt.incomingID)

			require.Error(t, err)
			assert.Equal(t, tt.full, errors.Is(err, ErrFull), "%v", err)
			assert.Empty(t, victims)
		})
	}
}

// planStored stores the entries, and in one later transaction a capture of
// incoming bytes and the plan that admits it.
func planStored(t *testing.T, stored []quotaEntry, incoming, unreclaimed int64, incomingID string) (victims []string, planErr error) {
	t.Helper()
	db := openQuotaDB(t)
	inQuotaTx(t, db, func(ctx context.Context, q *database.Queries) error {
		profileErr := q.InsertProfile(ctx, database.InsertProfileParams{ID: quotaProfile})
		return errors.Join(profileErr, insertQuotaEntries(ctx, q, stored...))
	})
	// The empty-named profile takes these bytes of the incoming ones.
	const profileBytes = 1 + 8

	inQuotaTx(t, db, func(ctx context.Context, q *database.Queries) error {
		capture := quotaEntry{id: quotaIncoming, at: quotaTime.Add(-time.Minute), bytes: incoming - profileBytes}
		require.NoError(t, insertQuotaEntries(ctx, q, capture))
		measured, err := measureDataset(ctx, q, unreclaimed)
		victims, planErr = measured.planAdmission(incomingID)
		return err
	})
	return victims, planErr
}

func TestCheckEdit_StoredReview_RefusesOnlyGrowthPastTheCap(t *testing.T) {
	const correction = "Lights off."
	tests := map[string]struct {
		total   int64
		stored  string
		text    string
		wantErr bool
		full    bool
	}{
		"growth to the cap":      {total: maxStoreBytes - 1, stored: correction, text: correction + "."},
		"growth past the cap":    {total: maxStoreBytes, stored: correction, text: correction + ".", wantErr: true, full: true},
		"growth above the cap":   {total: maxStoreBytes + 100, stored: correction, text: correction + ".", wantErr: true, full: true},
		"release past the cap":   {total: maxStoreBytes + 100, stored: correction, text: correction},
		"shrinking past the cap": {total: maxStoreBytes + 100, stored: correction, text: ""},
		"sizes that overflow":    {total: math.MaxInt64, stored: correction, text: correction + ".", wantErr: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			db := openQuotaDB(t)
			// The temporary recording would make room if an edit could evict.
			edited := quotaRecording(&quotaEntry{id: "a", keep: true, bytes: 200})
			edited.Validation, edited.CorrectText = "corrected", tt.stored
			temporary := quotaRecording(&quotaEntry{id: "b", bytes: 100})
			var unreclaimed int64
			inQuotaTx(t, db, func(ctx context.Context, q *database.Queries) error {
				insertErr := errors.Join(q.InsertRecording(ctx, edited), q.InsertRecording(ctx, temporary))
				stored := int64(200 + 100 + len("corrected") - len("unverified") + len(tt.stored))
				unreclaimed = tt.total - stored
				return insertErr
			})
			before := readQuotaRecordings(t, db)

			err := db.WithTx(t.Context(), func(q *database.Queries) error {
				old, oldErr := measureDataset(t.Context(), q, unreclaimed)
				changed, updateErr := q.UpdateReview(t.Context(), database.UpdateReviewParams{
					ID: "a", ExpectedRevision: quotaRevision, Revision: "s", Validation: "corrected", CorrectText: tt.text,
				})
				edit, editErr := measureDataset(t.Context(), q, unreclaimed)
				require.NoError(t, errors.Join(oldErr, updateErr, editErr))
				require.EqualValues(t, 1, changed)
				return checkEdit(old, edit)
			})

			if tt.wantErr {
				require.Error(t, err)
				assert.Equal(t, tt.full, errors.Is(err, ErrFull), "%v", err)
				assert.Equal(t, before, readQuotaRecordings(t, db))
				return
			}
			require.NoError(t, err)
			before[0].Keep, before[0].CorrectText, before[0].Revision = false, tt.text, "s"
			assert.Equal(t, before, readQuotaRecordings(t, db))
		})
	}
}

func readQuotaRecordings(t *testing.T, db *database.DB) (stored []database.Recording) {
	t.Helper()
	inQuotaTx(t, db, func(ctx context.Context, q *database.Queries) error {
		listed, err := q.ListRecordings(ctx)
		require.NoError(t, err)
		for i := range listed {
			recording, getErr := q.GetRecording(ctx, listed[i].ID)
			require.NoError(t, getErr)
			stored = append(stored, recording)
		}
		return nil
	})
	return stored
}
