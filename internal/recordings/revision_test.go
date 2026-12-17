package recordings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func snapshot(t *testing.T, s *Store, id string) Snapshot {
	t.Helper()
	got, err := s.Snapshot(id)
	require.NoError(t, err)
	require.NotEmpty(t, got.Revision)
	return got
}

func TestRevision_ListProjectsObservedRevision(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, "heard")
	rows, _, err := s.List("", 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, snapshot(t, s, rec.ID).Revision, rows[0].Revision)
}

func TestRevision_CompetingWriters_OneWins(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, "heard")
	old := snapshot(t, s, rec.ID)
	var wg sync.WaitGroup
	var results [2]error
	for i := range results {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i] = s.SetKeepIfRevision(rec.ID, old.Revision, true) }(i)
	}
	wg.Wait()
	var success, conflict int
	for _, err := range results {
		if err == nil {
			success++
		}
		if errors.Is(err, ErrConflict) {
			conflict++
		}
	}
	assert.Equal(t, 1, success)
	assert.Equal(t, 1, conflict)
}

func TestRevision_MissingInvalidAndWrongRecording_Conflict(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	a := save(t, s, "a")
	b := save(t, s, "b")
	other := snapshot(t, s, b.ID)
	before := snapshot(t, s, a.ID)
	for _, token := range []string{"", "bad", other.Revision} {
		assert.ErrorIs(t, s.SetKeepIfRevision(a.ID, token, true), ErrConflict)
	}
	assert.Equal(t, before, snapshot(t, s, a.ID))
	assert.ErrorIs(t, s.SetKeepIfRevision("20261125T153000Z-00000000", before.Revision, true), ErrNotFound)
}

func TestSetKeepSnapshotIfRevision_ReturnsCommittedState(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, "heard")
	before := snapshot(t, s, rec.ID)
	kept, err := s.SetKeepSnapshotIfRevision(rec.ID, before.Revision, true)
	require.NoError(t, err)
	assert.True(t, kept.Recording.Keep)
	assert.NotEqual(t, before.Revision, kept.Revision)
	assert.Equal(t, kept, snapshot(t, s, rec.ID))

	released, err := s.SetKeepSnapshotIfRevision(rec.ID, kept.Revision, false)
	require.NoError(t, err)
	assert.False(t, released.Recording.Keep)
	assert.True(t, kept.Recording.Keep, "the earlier result remains the state that was committed")
	assert.NotEqual(t, kept.Revision, released.Revision)
	_, err = s.SetKeepSnapshotIfRevision(rec.ID, kept.Revision, true)
	require.ErrorIs(t, err, ErrConflict)
}

type interveningRepository struct {
	inner     reviewRepository
	committed chan Snapshot
	resume    chan struct{}
}

func (r *interveningRepository) snapshot(id string) (Snapshot, error) {
	return r.inner.snapshot(id)
}

func (r *interveningRepository) updateIfRevision(id, revision string, change reviewChange) (Snapshot, error) {
	result, err := r.inner.updateIfRevision(id, revision, change)
	if err != nil {
		return result, err
	}
	r.committed <- result
	<-r.resume
	return result, nil
}

func TestSetKeep_ReturnsOwnSnapshotAfterInterveningWrite(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, "synthetic")
	initial := snapshot(t, s, rec.ID)
	repo := &interveningRepository{inner: jsonRetention{store: s}, committed: make(chan Snapshot), resume: make(chan struct{})}
	domain := reviewDomain{repository: repo}
	type outcome struct {
		snap Snapshot
		err  error
	}
	finished := make(chan outcome, 1)
	go func() {
		result, err := domain.setKeep(rec.ID, initial.Revision, true)
		finished <- outcome{result, err}
	}()
	first := <-repo.committed
	second, err := s.SetKeepSnapshotIfRevision(rec.ID, first.Revision, false)
	close(repo.resume)
	require.NoError(t, err)
	result := <-finished
	require.NoError(t, result.err)
	assert.True(t, result.snap.Recording.Keep)
	assert.Equal(t, first.Revision, result.snap.Revision)
	assert.NotEqual(t, second.Revision, result.snap.Revision)
	assert.False(t, snapshot(t, s, rec.ID).Recording.Keep)
}

func TestRevision_ABAAndRestart_StaleNeverRevives(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, "heard")
	a := snapshot(t, s, rec.ID)
	require.NoError(t, s.SetKeepIfRevision(rec.ID, a.Revision, true))
	b := snapshot(t, s, rec.ID)
	require.NoError(t, s.SetKeepIfRevision(rec.ID, b.Revision, false))
	reopened, _ := openStore(t, dir)
	current := snapshot(t, reopened, rec.ID)
	assert.False(t, current.Recording.Keep)
	assert.NotEqual(t, a.Revision, current.Revision)
	assert.ErrorIs(t, reopened.SetKeepIfRevision(rec.ID, a.Revision, true), ErrConflict)
	assert.ErrorIs(t, reopened.SetKeepIfRevision(rec.ID, b.Revision, true), ErrConflict)
	require.NoError(t, reopened.SetKeepIfRevision(rec.ID, current.Revision, true))
	again, _ := openStore(t, dir)
	assert.True(t, snapshot(t, again, rec.ID).Recording.Keep)
}

func TestRevision_LegacyFlaggedRelease_ReopensWithoutLosingCorrection(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"old","keep":false,"transcriptionError":true,"correctText":"new","profiles":[]}`)
	plantPair(t, dir, plantedCorruptID, original)
	s, _ := openStore(t, dir)
	before := snapshot(t, s, plantedCorruptID)
	audio := fileBytes(t, filepath.Join(dir, plantedCorruptID+opusSuffix))
	assert.True(t, before.Recording.Keep)
	assert.Equal(t, original, fileBytes(t, metadataPath(dir, plantedCorruptID)))
	require.ErrorIs(t, s.SetKeep(plantedCorruptID, false), ErrFlaggedKept)
	require.NoError(t, s.SetKeepIfRevision(plantedCorruptID, before.Revision, false))
	reopened, _ := openStore(t, dir)
	got := snapshot(t, reopened, plantedCorruptID)
	assert.False(t, got.Recording.Keep)
	assert.True(t, got.Recording.TranscriptionError)
	assert.Equal(t, "new", got.Recording.CorrectText)
	assert.Equal(t, "old", got.Recording.Transcript)
	assert.Equal(t, before.Recording.At, got.Recording.At)
	assert.Equal(t, audio, fileBytes(t, filepath.Join(dir, plantedCorruptID+opusSuffix)))
	assert.ErrorIs(t, reopened.SetKeepIfRevision(plantedCorruptID, before.Revision, true), ErrConflict)
}

func TestRevision_UnversionedWrites_InvalidateSnapshot(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, "heard")
	old := snapshot(t, s, rec.ID)
	require.NoError(t, s.Annotate(rec.ID, Annotation{Keep: true}))
	assert.ErrorIs(t, s.SetKeepIfRevision(rec.ID, old.Revision, false), ErrConflict)
	current := snapshot(t, s, rec.ID)
	require.NoError(t, s.SetKeep(rec.ID, false))
	assert.ErrorIs(t, s.SetKeepIfRevision(rec.ID, current.Revision, true), ErrConflict)
}

func TestRevision_WriteFailure_LeavesEverythingUnchanged(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, "heard")
	before := snapshot(t, s, rec.ID)
	metadata := fileBytes(t, metadataPath(dir, rec.ID))
	audio := fileBytes(t, filepath.Join(dir, rec.ID+opusSuffix))
	size := recordingBytes(t, dir, rec)
	indexBytes := s.byID[rec.ID].jsonBytes
	s.write = func(string, []byte) error { return fmt.Errorf("injected write failure") }
	require.Error(t, s.SetKeepIfRevision(rec.ID, before.Revision, true))
	assert.Equal(t, metadata, fileBytes(t, metadataPath(dir, rec.ID)))
	assert.Equal(t, audio, fileBytes(t, filepath.Join(dir, rec.ID+opusSuffix)))
	assert.Equal(t, size, recordingBytes(t, dir, rec))
	assert.Equal(t, indexBytes, s.byID[rec.ID].jsonBytes)
	assert.Equal(t, []string{rec.ID}, ids(t, s))
	assert.Equal(t, before, snapshot(t, s, rec.ID))
	reopened, _ := openStore(t, dir)
	assert.Equal(t, before, snapshot(t, reopened, rec.ID))
}

func TestRevision_DeletedProfile_DoesNotChangeRevisionOrReturn(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, "heard")
	profile, err := s.AddProfile("Alice")
	require.NoError(t, err)
	require.NoError(t, s.Annotate(rec.ID, Annotation{Keep: true, Profiles: []string{profile.ID}}))
	before := snapshot(t, s, rec.ID)
	require.NoError(t, s.DeleteProfile(profile.ID))
	reopened, _ := openStore(t, dir)
	after := snapshot(t, reopened, rec.ID)
	assert.Empty(t, after.Recording.Profiles)
	assert.Equal(t, before.Revision, after.Revision)
	assert.Equal(t, before.Recording.At, after.Recording.At)
	assert.Equal(t, before.Recording.Keep, after.Recording.Keep)
	require.NoError(t, reopened.SetKeepIfRevision(rec.ID, before.Revision, false))
	again, _ := openStore(t, dir)
	assert.Empty(t, snapshot(t, again, rec.ID).Recording.Profiles)
}

func TestRevision_UnsupportedFormat_IsProtectedAndUnchanged(t *testing.T) {
	for _, field := range []string{`"version":2`, `"version":null`, `"revision":"orphan"`, `"version":1,"revision":"bad"`, `"version":3,"revision":"` + strings.Repeat("a", 64) + `"`} {
		t.Run(field, func(t *testing.T) {
			dir := t.TempDir()
			data := []byte(fmt.Sprintf(`{"at":"2026-11-25T12:00:00Z","keep":false,%s}`, field))
			plantPair(t, dir, plantedCorruptID, data)
			s, _ := openStore(t, dir)
			assert.NotContains(t, ids(t, s), plantedCorruptID)
			require.Error(t, s.SetKeepIfRevision(plantedCorruptID, "", true))
			assert.Equal(t, data, fileBytes(t, metadataPath(dir, plantedCorruptID)))
			assert.FileExists(t, filepath.Join(dir, plantedCorruptID+opusSuffix))
		})
	}
}

func TestRevision_LegacyUpgradeAtCap_UsesRealGrowthWithoutEviction(t *testing.T) {
	legacy := []byte(`{"at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"old","keep":false}`)
	measure := t.TempDir()
	plantPair(t, measure, plantedCorruptID, legacy)
	m, _ := openStore(t, measure)
	ms := snapshot(t, m, plantedCorruptID)
	require.NoError(t, m.SetKeepIfRevision(plantedCorruptID, ms.Revision, true))
	growth := int64(len(fileBytes(t, metadataPath(measure, plantedCorruptID))) - len(legacy))
	require.Positive(t, growth)
	for _, slack := range []int64{0, -1} {
		t.Run(fmt.Sprint(slack), func(t *testing.T) {
			dir := t.TempDir()
			plantPair(t, dir, plantedCorruptID, legacy)
			s, _ := openStore(t, dir)
			other := save(t, s, "other")
			snap := snapshot(t, s, plantedCorruptID)
			s.maxBytes = int64(len(legacy)+len("audio")) + recordingBytes(t, dir, other) + growth + slack
			err := s.SetKeepIfRevision(plantedCorruptID, snap.Revision, true)
			if slack == 0 {
				require.NoError(t, err)
				assert.True(t, snapshot(t, s, plantedCorruptID).Recording.Keep)
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(fileBytes(t, metadataPath(dir, plantedCorruptID)), &fields))
				assert.JSONEq(t, `2`, string(fields["version"]))
			} else {
				require.ErrorIs(t, err, ErrFull)
				assert.Equal(t, legacy, fileBytes(t, metadataPath(dir, plantedCorruptID)))
				assert.Equal(t, snap, snapshot(t, s, plantedCorruptID))
			}
			assert.Contains(t, ids(t, s), other.ID)
		})
	}
}

func TestRevision_CurrentFormat_UnsupportedMutationDoesNotRewrite(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, "heard")
	old := snapshot(t, s, rec.ID)
	bad := []byte(`{"version":99,"at":"2026-11-25T15:30:00Z","keep":true}`)
	require.NoError(t, os.WriteFile(metadataPath(dir, rec.ID), bad, 0o600))
	require.Error(t, s.SetKeepIfRevision(rec.ID, old.Revision, false))
	assert.Equal(t, bad, fileBytes(t, metadataPath(dir, rec.ID)))
}

func TestRevision_NewEncoding_PersistsAndChangesForIdenticalWrite(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, "heard")
	first := snapshot(t, s, rec.ID)
	data := fileBytes(t, metadataPath(dir, rec.ID))
	reopened, _ := openStore(t, dir)
	assert.Equal(t, first, snapshot(t, reopened, rec.ID))
	require.NoError(t, reopened.SetKeep(rec.ID, false))
	now := snapshot(t, reopened, rec.ID)
	assert.NotEqual(t, first.Revision, now.Revision)
	assert.ErrorIs(t, reopened.SetKeepIfRevision(rec.ID, first.Revision, true), ErrConflict)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	assert.JSONEq(t, `2`, string(fields["version"]))
	var generation string
	require.NoError(t, json.Unmarshal(fields["revision"], &generation))
	assert.Regexp(t, `^[0-9a-f]{64}$`, generation)
}

func TestRevision_CurrentRelease_ExactCapAndNoEviction(t *testing.T) {
	for _, slack := range []int64{0, -1} {
		t.Run(fmt.Sprint(slack), func(t *testing.T) {
			dir := t.TempDir()
			s, _ := openStore(t, dir)
			older := save(t, s, "older")
			rec := save(t, s, "heard")
			require.NoError(t, s.SetKeep(rec.ID, true))
			before := snapshot(t, s, rec.ID)
			bytes := fileBytes(t, metadataPath(dir, rec.ID))
			// The fixed-width revision does not change length; false is one byte longer than true.
			s.maxBytes = recordingBytes(t, dir, older) + recordingBytes(t, dir, rec) + 1 + slack
			err := s.SetKeepIfRevision(rec.ID, before.Revision, false)
			if slack == 0 {
				require.NoError(t, err)
				assert.False(t, snapshot(t, s, rec.ID).Recording.Keep)
			} else {
				require.ErrorIs(t, err, ErrFull)
				assert.Equal(t, bytes, fileBytes(t, metadataPath(dir, rec.ID)))
				assert.Equal(t, before, snapshot(t, s, rec.ID))
			}
			assert.Contains(t, ids(t, s), older.ID)
		})
	}
}

func TestRevision_MetadataBound_AtLimitAcceptedAndGrowthRejected(t *testing.T) {
	const limit = 7 << 20
	dir := t.TempDir()
	prefix := `{"version":2,"revision":"` + strings.Repeat("a", 64) + `","at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"`
	suffix := `","keep":true,"transcriptionError":false,"correctText":"","profiles":[],"validation":"unverified"}`
	data := []byte(prefix + strings.Repeat("x", limit-len(prefix)-len(suffix)) + suffix)
	require.Len(t, data, limit)
	plantPair(t, dir, plantedCorruptID, data)
	s, _ := openStore(t, dir)
	before := snapshot(t, s, plantedCorruptID)
	require.NoError(t, s.SetKeepIfRevision(plantedCorruptID, before.Revision, true))
	after := snapshot(t, s, plantedCorruptID)
	assert.Equal(t, limit, len(fileBytes(t, metadataPath(dir, plantedCorruptID))))
	// false is one byte longer than true, exceeding the read bound.
	err := s.SetKeepIfRevision(plantedCorruptID, after.Revision, false)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Equal(t, after.Revision, snapshot(t, s, plantedCorruptID).Revision)
	assert.True(t, snapshot(t, s, plantedCorruptID).Recording.Keep)
	assert.Equal(t, limit, len(fileBytes(t, metadataPath(dir, plantedCorruptID))))
}

func TestRevision_LegacyEmptyCorrection_ReleaseSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"heard","keep":false,"transcriptionError":true,"correctText":"","profiles":[]}`)
	plantPair(t, dir, plantedCorruptID, data)
	s, _ := openStore(t, dir)
	before := snapshot(t, s, plantedCorruptID)
	require.True(t, before.Recording.Keep)
	require.NoError(t, s.SetKeepIfRevision(plantedCorruptID, before.Revision, false))
	reopened, _ := openStore(t, dir)
	got := snapshot(t, reopened, plantedCorruptID)
	assert.False(t, got.Recording.Keep)
	assert.True(t, got.Recording.TranscriptionError)
	assert.Empty(t, got.Recording.CorrectText)
	assert.Equal(t, "heard", got.Recording.Transcript)
	assert.Equal(t, before.Recording.At, got.Recording.At)
}
