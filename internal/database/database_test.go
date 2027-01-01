package database

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	recordingID   = "20261125T153000Z-1a2b3c4d"
	firstRevision = "revision-1"
	nextRevision  = "revision-2"
	spokenText    = "Turn off the kitchen lights."

	unverified = "unverified"
	accepted   = "accepted"
	corrected  = "corrected"

	anna = "3f9a1c0b7d2e4a65"
	ben  = "0b7d2e4a653f9a1c"
	cleo = "7d2e4a653f9a1c0b"

	// synchronousExtra is SQLite's number for synchronous=EXTRA.
	synchronousExtra = 3

	privateDir  = 0o700
	privateFile = 0o600
	sharedFile  = 0o644
)

// finished is when the test recordings were transcribed.
var finished = time.Date(2026, time.November, 25, 15, 30, 0, 123456789, time.UTC)

func newRecording(id string, at time.Time) InsertRecordingParams {
	return InsertRecordingParams{
		ID:         id,
		AtSeconds:  at.Unix(),
		AtNanos:    int64(at.Nanosecond()),
		DurationMs: 2140,
		Source:     "wyoming",
		Transcript: spokenText,
		Validation: unverified,
		Revision:   firstRevision,
		AudioBytes: 8560,
	}
}

func openDB(t *testing.T, path string) *DB {
	t.Helper()
	db, err := Open(t.Context(), path)
	require.NoError(t, err)
	return db
}

func closeDB(t *testing.T, db *DB) {
	t.Helper()
	require.NoError(t, db.Close(context.Background()))
}

func newDB(t *testing.T) *DB {
	t.Helper()
	db := openDB(t, filepath.Join(t.TempDir(), "voice.db"))
	t.Cleanup(func() { closeDB(t, db) })
	return db
}

func inTx(t *testing.T, db *DB, fn func(ctx context.Context, q *Queries) error) {
	t.Helper()
	require.NoError(t, db.WithTx(t.Context(), func(q *Queries) error { return fn(t.Context(), q) }))
}

func insertRecordings(t *testing.T, db *DB, recordings ...InsertRecordingParams) {
	t.Helper()
	inTx(t, db, func(ctx context.Context, q *Queries) error {
		for i := range recordings {
			if err := q.InsertRecording(ctx, recordings[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

func storedRecording(t *testing.T, db *DB, id string) (got Recording) {
	t.Helper()
	inTx(t, db, func(ctx context.Context, q *Queries) (err error) {
		got, err = q.GetRecording(ctx, id)
		return err
	})
	return got
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	return info.Mode()
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// alter changes a closed database file as another program would.
func alter(t *testing.T, path string, statements ...string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	for _, statement := range statements {
		_, err = raw.ExecContext(t.Context(), statement)
		require.NoError(t, err, statement)
	}
	require.NoError(t, raw.Close())
}

func TestOpen_FreshThenRepeated_KeepsPrivateFileAtLiteralPath(t *testing.T) {
	name := "voice #1%41?mode=memory&_pragma=x.db"
	dir := filepath.Join(t.TempDir(), "new")
	path := filepath.Join(dir, name)

	db := openDB(t, path)
	insertRecordings(t, db, newRecording(recordingID, finished))
	closeDB(t, db)

	require.Equal(t, []string{name}, fileNames(t, dir))
	assert.Equal(t, os.ModeDir|privateDir, modeOf(t, dir))
	assert.Equal(t, os.FileMode(privateFile), modeOf(t, path))

	// A restore may leave the file readable by others.
	require.NoError(t, os.Chmod(path, sharedFile))
	db = openDB(t, path)
	defer closeDB(t, db)
	assert.Equal(t, os.FileMode(privateFile), modeOf(t, path))
	assert.Equal(t, spokenText, storedRecording(t, db, recordingID).Transcript)
}

func TestOpen_Cancelled_CreatesNothing(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := Open(ctx, filepath.Join(dir, "voice.db"))

	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, fileNames(t, dir))
}

func TestOpen_UnusableDatabase_RefusedUnchanged(t *testing.T) {
	statements := func(list ...string) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			t.Helper()
			alter(t, path, list...)
		}
	}
	tests := map[string]struct {
		damage func(t *testing.T, path string)
		want   string
	}{
		"dirty":               {statements("UPDATE schema_migrations SET dirty = 1"), "did not finish"},
		"newer":               {statements("UPDATE schema_migrations SET version = 1000"), "newer"},
		"no version":          {statements("DELETE FROM schema_migrations"), "version"},
		"second version":      {statements("INSERT INTO schema_migrations VALUES (1000, 1)"), "2 version records"},
		"malformed version":   {statements("UPDATE schema_migrations SET version = 'one'"), "version"},
		"another application": {statements("DROP TABLE schema_migrations"), "version"},
		"lost table":          {statements("DROP TABLE recording_speakers"), "recording_speakers"},
		"lost constraints": {statements(
			"DROP TABLE recording_speakers",
			"CREATE TABLE recording_speakers (recording_id TEXT, position INTEGER, profile_id TEXT)",
		), "recording_speakers"},
		"damaged page": {damageRecordingsPage, "damaged"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "voice.db")
			db := openDB(t, path)
			insertRecordings(t, db, newRecording(recordingID, finished))
			closeDB(t, db)
			tt.damage(t, path)
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			_, err = Open(t.Context(), path)

			assert.ErrorContains(t, err, tt.want)
			after, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			assert.True(t, bytes.Equal(before, after), "a refused database was changed")
			assert.Equal(t, []string{"voice.db"}, fileNames(t, dir))
		})
	}
}

// damageRecordingsPage overwrites the page that holds the recordings and
// leaves the file's header and schema readable.
func damageRecordingsPage(t *testing.T, path string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	var page, size int64
	require.NoError(t, raw.QueryRowContext(t.Context(),
		"SELECT rootpage, page_size FROM sqlite_schema, pragma_page_size WHERE name = 'recordings'").Scan(&page, &size))
	require.NoError(t, raw.Close())

	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteAt(make([]byte, size), (page-1)*size)
	require.NoError(t, errors.Join(err, file.Close()))
}

// openVersionOne creates the database as the release with migration 1 alone
// left it.
func openVersionOne(t *testing.T, path string) *DB {
	t.Helper()
	require.NoError(t, os.WriteFile(path, nil, privateFile))
	handle, err := sql.Open(driverName, dataSource(path))
	require.NoError(t, err)
	handle.SetMaxOpenConns(1)
	migrator, err := newMigrator(handle)
	require.NoError(t, err)
	require.NoError(t, migrator.Migrate(1))
	return &DB{sql: handle, turn: make(chan struct{}, 1), closing: make(chan struct{})}
}

func TestOpen_VersionOneDatabase_UpgradedWithItsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voice.db")
	reviewed := newRecording(recordingID, finished)
	reviewed.Validation, reviewed.CorrectText, reviewed.Keep = corrected, "Turn on the lights.", true
	old := openVersionOne(t, path)
	_, err := old.sql.ExecContext(t.Context(), "INSERT INTO recordings VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		reviewed.ID, reviewed.AtSeconds, reviewed.AtNanos, reviewed.DurationMs, reviewed.Source, reviewed.Transcript,
		reviewed.Validation, reviewed.CorrectText, reviewed.Keep, reviewed.Revision, reviewed.AudioBytes)
	require.NoError(t, err)
	inTx(t, old, func(ctx context.Context, q *Queries) error {
		require.NoError(t, q.InsertProfile(ctx, InsertProfileParams{ID: anna, Name: "Anna"}))
		return q.InsertSpeaker(ctx, InsertSpeakerParams{RecordingID: recordingID, ProfileID: anna})
	})
	closeDB(t, old)

	db := openDB(t, path)
	defer closeDB(t, db)

	assert.Equal(t, Recording(reviewed), storedRecording(t, db, recordingID))
	inTx(t, db, func(ctx context.Context, q *Queries) error {
		speakers, err := q.ListSpeakers(ctx, recordingID)
		assert.Equal(t, []ListSpeakersRow{{anna, "Anna"}}, speakers)
		return err
	})
	inTx(t, db, func(ctx context.Context, q *Queries) error {
		pending, err := q.SumPendingAudioBytes(ctx)
		assert.Zero(t, pending)
		return err
	})
}

func TestOpen_Symlink_RefusedTargetUntouched(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "voice.db")
	require.NoError(t, os.WriteFile(target, nil, sharedFile))
	require.NoError(t, os.Symlink(target, link))

	_, err := Open(t.Context(), link)

	assert.ErrorContains(t, err, "not a regular file")
	assert.Equal(t, os.FileMode(sharedFile), modeOf(t, target))
	content, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Empty(t, content)
}

// The pool may replace its connection at any time, and another program may
// have left the file in WAL mode. Neither may lose a setting.
func TestOpen_WALFileAndNewConnection_KeepSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "voice.db")
	closeDB(t, openDB(t, path))
	alter(t, path, "PRAGMA journal_mode = WAL")
	db := openDB(t, path)
	defer closeDB(t, db)
	conn, err := db.sql.Conn(t.Context())
	require.NoError(t, err)
	require.ErrorIs(t, conn.Raw(func(any) error { return driver.ErrBadConn }), driver.ErrBadConn)

	// A power loss after a commit cannot be staged here, so this reads the
	// setting that makes the commit survive one.
	var synchronous int
	require.NoError(t, db.sql.QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&synchronous))
	assert.Equal(t, synchronousExtra, synchronous)

	inTx(t, db, func(ctx context.Context, q *Queries) error {
		require.NoError(t, q.InsertRecording(ctx, newRecording(recordingID, finished)))
		assert.ElementsMatch(t, []string{"voice.db", "voice.db-journal"}, fileNames(t, dir))
		assert.Equal(t, os.FileMode(privateFile), modeOf(t, path+"-journal"))
		return nil
	})

	err = db.WithTx(t.Context(), func(q *Queries) error {
		return q.InsertSpeaker(t.Context(), InsertSpeakerParams{RecordingID: recordingID, ProfileID: anna})
	})
	assert.ErrorContains(t, err, "FOREIGN KEY", "a speaker without a profile was accepted")

	inTx(t, db, func(ctx context.Context, q *Queries) error {
		_, deleteErr := q.DeleteRecording(ctx, recordingID)
		return deleteErr
	})
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(content), spokenText, "a deleted transcript is still in the file")
}

func TestWithTx_CallbackFails_ChangesNothing(t *testing.T) {
	db := newDB(t)
	insertRecordings(t, db, newRecording(recordingID, finished))
	before := storedRecording(t, db, recordingID)
	refused := errors.New("refused")

	err := db.WithTx(t.Context(), func(q *Queries) error {
		changed, updateErr := q.UpdateReview(t.Context(), UpdateReviewParams{
			ID: recordingID, ExpectedRevision: firstRevision, Revision: nextRevision, Validation: accepted, Keep: true,
		})
		require.NoError(t, updateErr)
		require.EqualValues(t, 1, changed)
		return refused
	})

	require.ErrorIs(t, err, refused)
	assert.Equal(t, before, storedRecording(t, db, recordingID))
}

// holdTx starts a transaction that adds a profile and then waits for commit
// to close. It runs in a synctest bubble.
func holdTx(db *DB) (commit chan struct{}, committed chan error) {
	commit, committed = make(chan struct{}), make(chan error, 1)
	go func() {
		committed <- db.WithTx(context.Background(), func(q *Queries) error {
			err := q.InsertProfile(context.Background(), InsertProfileParams{ID: anna, Name: "Anna"})
			<-commit
			return err
		})
	}()
	synctest.Wait()
	return commit, committed
}

func TestClose_RunningTransaction_WaitsUntilCommitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voice.db")
	synctest.Test(t, func(t *testing.T) {
		db := openDB(t, path)
		commit, committed := holdTx(db)
		closed, late := make(chan error, 1), make(chan error, 1)

		go func() { closed <- db.Close(context.Background()) }()
		synctest.Wait()
		go func() {
			late <- db.WithTx(context.Background(), func(q *Queries) error {
				return q.InsertProfile(context.Background(), InsertProfileParams{ID: ben, Name: "Ben"})
			})
		}()
		synctest.Wait()
		assert.Empty(t, closed, "Close returned while a transaction ran")
		assert.Len(t, late, 1, "a transaction that began after Close was not refused at once")

		close(commit)
		require.NoError(t, <-committed)
		require.NoError(t, <-closed)
		require.Error(t, <-late)
	})

	db := openDB(t, path)
	defer closeDB(t, db)
	inTx(t, db, func(ctx context.Context, q *Queries) error {
		profiles, err := q.ListProfiles(ctx)
		assert.Equal(t, []ListProfilesRow{{anna, "Anna"}}, profiles)
		return err
	})
}

func TestClose_ContextEnds_ReturnsWhileTransactionRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voice.db")
	synctest.Test(t, func(t *testing.T) {
		db := openDB(t, path)
		commit, committed := holdTx(db)
		closed := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())

		go func() { closed <- db.Close(ctx) }()
		synctest.Wait()
		assert.Empty(t, closed, "Close returned before its context ended")
		cancel()
		synctest.Wait()
		assert.Len(t, closed, 1, "Close outlasted its context")
		assert.Empty(t, committed)

		close(commit)
		require.NoError(t, <-committed)
		require.ErrorIs(t, <-closed, context.Canceled)
	})
}

func TestUpdateReview_EveryState_KeepsRecordingAndRetention(t *testing.T) {
	db := newDB(t)
	insertRecordings(t, db, newRecording(recordingID, finished))
	want := Recording(newRecording(recordingID, finished))
	require.Equal(t, want, storedRecording(t, db, recordingID))

	// Each step reviews the state the step before it left. An empty text in
	// a corrected recording says that nobody spoke.
	steps := []UpdateReviewParams{
		{Validation: corrected, CorrectText: "Turn on the lights.", Keep: false},
		{Validation: corrected, CorrectText: "", Keep: false},
		{Validation: accepted, Keep: false},
		{Validation: unverified, Keep: true},
	}
	for i, step := range steps {
		step.ID, step.ExpectedRevision, step.Revision = recordingID, want.Revision, want.Revision+"+"
		want.Validation, want.CorrectText, want.Keep, want.Revision = step.Validation, step.CorrectText, step.Keep, step.Revision
		stale := step
		stale.ExpectedRevision, stale.CorrectText, stale.Validation = "stale", "", accepted

		inTx(t, db, func(ctx context.Context, q *Queries) error {
			changed, err := q.UpdateReview(ctx, step)
			assert.EqualValues(t, 1, changed, "step %d", i)
			return err
		})
		inTx(t, db, func(ctx context.Context, q *Queries) error {
			changed, err := q.UpdateReview(ctx, stale)
			assert.Zero(t, changed, "step %d: a stale revision changed the recording", i)
			return err
		})

		assert.Equal(t, want, storedRecording(t, db, recordingID), "step %d", i)
	}
}

func TestListRecordings_SameSecond_OrderedByNanosecondThenID(t *testing.T) {
	db := newDB(t)
	insertRecordings(t, db,
		newRecording("e", finished.Add(time.Second)),
		newRecording("a", finished.Add(time.Nanosecond)),
		newRecording("d", finished),
		newRecording("b", finished.Add(-time.Second)),
		newRecording("c", finished),
	)

	var ids []string
	inTx(t, db, func(ctx context.Context, q *Queries) error {
		listed, err := q.ListRecordings(ctx)
		for i := range listed {
			ids = append(ids, listed[i].ID)
		}
		return err
	})

	assert.Equal(t, []string{"b", "c", "d", "a", "e"}, ids)
}

func TestSpeakers_ProfileChangesThenRecordingDeleted_KeepOrderAndRevision(t *testing.T) {
	const otherID = "20261125T153001Z-5e6f7a8b"
	db := newDB(t)
	insertRecordings(t, db, newRecording(recordingID, finished), newRecording(otherID, finished))
	before, otherBefore := storedRecording(t, db, recordingID), storedRecording(t, db, otherID)
	inTx(t, db, func(ctx context.Context, q *Queries) error {
		var err error
		for _, profile := range []InsertProfileParams{{ID: cleo, Name: "Cleo"}, {ID: anna, Name: "Anna"}, {ID: ben, Name: "Ben"}} {
			err = errors.Join(err, q.InsertProfile(ctx, profile))
		}
		for recording, speakers := range map[string][]string{recordingID: {ben, cleo, anna}, otherID: {cleo, anna}} {
			for i, id := range speakers {
				err = errors.Join(err, q.InsertSpeaker(ctx, InsertSpeakerParams{RecordingID: recording, Position: int64(i), ProfileID: id}))
			}
		}
		return err
	})
	profiles := func() (listed []ListProfilesRow) {
		inTx(t, db, func(ctx context.Context, q *Queries) (err error) {
			listed, err = q.ListProfiles(ctx)
			return err
		})
		return listed
	}
	speakers := func(recording string) (listed []ListSpeakersRow) {
		inTx(t, db, func(ctx context.Context, q *Queries) (err error) {
			listed, err = q.ListSpeakers(ctx, recording)
			return err
		})
		return listed
	}
	assert.Equal(t, []ListProfilesRow{{cleo, "Cleo"}, {anna, "Anna"}, {ben, "Ben"}}, profiles())
	assert.Equal(t, []ListSpeakersRow{{ben, "Ben"}, {cleo, "Cleo"}, {anna, "Anna"}}, speakers(recordingID))
	assert.Equal(t, []ListSpeakersRow{{cleo, "Cleo"}, {anna, "Anna"}}, speakers(otherID))

	inTx(t, db, func(ctx context.Context, q *Queries) error {
		_, renameErr := q.RenameProfile(ctx, RenameProfileParams{ID: anna, Name: "Anne"})
		_, deleteErr := q.DeleteProfile(ctx, cleo)
		return errors.Join(renameErr, deleteErr)
	})

	assert.Equal(t, []ListSpeakersRow{{ben, "Ben"}, {anna, "Anne"}}, speakers(recordingID))
	assert.Equal(t, []ListSpeakersRow{{anna, "Anne"}}, speakers(otherID))
	assert.Equal(t, before, storedRecording(t, db, recordingID))
	assert.Equal(t, otherBefore, storedRecording(t, db, otherID))

	inTx(t, db, func(ctx context.Context, q *Queries) error {
		deleted, err := q.DeleteRecording(ctx, recordingID)
		assert.EqualValues(t, 1, deleted)
		return err
	})
	assert.Equal(t, []ListProfilesRow{{anna, "Anne"}, {ben, "Ben"}}, profiles())
	assert.Empty(t, speakers(recordingID))
	assert.Equal(t, []ListSpeakersRow{{anna, "Anne"}}, speakers(otherID))
}

// Each case breaks one rule of the stored format that nothing after the
// insert would notice.
func TestInsertRecording_OutsideFormat_Refused(t *testing.T) {
	tests := map[string]func(*InsertRecordingParams){
		"nanoseconds past a second":         func(r *InsertRecordingParams) { r.AtNanos = int64(time.Second) },
		"negative duration":                 func(r *InsertRecordingParams) { r.DurationMs = -1 },
		"negative size":                     func(r *InsertRecordingParams) { r.AudioBytes = -1 },
		"unknown validation":                func(r *InsertRecordingParams) { r.Validation = "" },
		"correction without the validation": func(r *InsertRecordingParams) { r.CorrectText = spokenText },
		"no revision":                       func(r *InsertRecordingParams) { r.Revision = "" },
	}
	db := newDB(t)
	for name, spoil := range tests {
		t.Run(name, func(t *testing.T) {
			recording := newRecording(recordingID, finished)
			spoil(&recording)
			err := db.WithTx(t.Context(), func(q *Queries) error { return q.InsertRecording(t.Context(), recording) })
			assert.ErrorContains(t, err, "CHECK constraint failed")
		})
	}
}

func TestInsertSpeaker_Repeated_Refused(t *testing.T) {
	db := newDB(t)
	insertRecordings(t, db, newRecording(recordingID, finished))

	err := db.WithTx(t.Context(), func(q *Queries) error {
		require.NoError(t, q.InsertProfile(t.Context(), InsertProfileParams{ID: anna, Name: "Anna"}))
		require.NoError(t, q.InsertSpeaker(t.Context(), InsertSpeakerParams{RecordingID: recordingID, ProfileID: anna}))
		return q.InsertSpeaker(t.Context(), InsertSpeakerParams{RecordingID: recordingID, Position: 1, ProfileID: anna})
	})

	assert.ErrorContains(t, err, "UNIQUE constraint failed")
}
