package recordings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// edit applies e to the recording id at its current revision and checks that
// the snapshot it returns is what a fresh read sees.
func edit(t *testing.T, s *Store, id string, e *Edit) Snapshot {
	t.Helper()
	got, err := s.AnnotateIfRevision(id, snapshot(t, s, id).Revision, e)
	require.NoError(t, err)
	require.Equal(t, snapshot(t, s, id), got)
	return got
}

func ptr[T any](v T) *T { return &v }

// requireParity checks that List shows what Snapshot shows, the transcript
// preview and the correct text apart.
func requireParity(t *testing.T, s *Store, id string) {
	t.Helper()
	full := snapshot(t, s, id).Recording
	list, _, err := s.List("", math.MaxInt)
	require.NoError(t, err)
	for i := range list {
		if list[i].ID != id {
			continue
		}
		listed := list[i]
		listed.Transcript, listed.CorrectText = full.Transcript, full.CorrectText
		require.Equal(t, full, listed)
		return
	}
	require.Failf(t, "not listed", "%s is not in the list", id)
}

// reopenSame reopens dir and checks that id reads back exactly as before,
// revision included.
func reopenSame(t *testing.T, dir, id string, want *Snapshot) *Store {
	t.Helper()
	reopened, _ := openStore(t, dir)
	require.Equal(t, *want, snapshot(t, reopened, id))
	requireParity(t, reopened, id)
	return reopened
}

func TestAnnotateIfRevision_Verdicts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transcript string
		edit       Edit
		validation Validation
		correct    string
		nonSpeech  bool
	}{
		{"accept", heardText, Edit{Verdict: Accept}, Accepted, "", false},
		{"correct", heardText, Edit{Verdict: Correct, CorrectText: spokenText}, Corrected, spokenText, false},
		{"correct to the transcript is acceptance", heardText, Edit{Verdict: Correct, CorrectText: heardText}, Accepted, "", false},
		{"non-speech of an empty original is accepted", "", Edit{Verdict: MarkNonSpeech}, Accepted, "", true},
		{"accepting an empty original is non-speech", "", Edit{Verdict: Accept}, Accepted, "", true},
		{"non-speech of words is corrected to empty", heardText, Edit{Verdict: MarkNonSpeech}, Corrected, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, _ := openStore(t, dir)
			rec := save(t, s, tc.transcript)
			before := snapshot(t, s, rec.ID)
			require.False(t, before.Recording.Keep)
			audio := fileBytes(t, filepath.Join(dir, rec.ID+opusSuffix))

			got := edit(t, s, rec.ID, &tc.edit)

			r := got.Recording
			assert.Equal(t, tc.validation, r.Validation)
			assert.Equal(t, tc.validation == Corrected, r.TranscriptionError)
			assert.Equal(t, tc.correct, r.CorrectText)
			assert.Equal(t, tc.nonSpeech, r.NonSpeech)
			assert.True(t, r.Keep, "a direct annotation keeps")
			assert.Equal(t, tc.transcript, r.Transcript)
			assert.Equal(t, before.Recording.At, r.At)
			assert.Equal(t, before.Recording.Duration, r.Duration)
			assert.Equal(t, before.Recording.Source, r.Source)
			assert.NotEqual(t, before.Revision, got.Revision)
			assert.Equal(t, audio, fileBytes(t, filepath.Join(dir, rec.ID+opusSuffix)))
			requireParity(t, s, rec.ID)
			reopenSame(t, dir, rec.ID, &got)
		})
	}
}

func TestAnnotateIfRevision_UnassessedEmptyOriginalStaysUnverified(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, "")
	got := snapshot(t, s, rec.ID)
	assert.Equal(t, Unverified, got.Recording.Validation)
	assert.False(t, got.Recording.NonSpeech)
	require.NoError(t, s.SetKeepIfRevision(rec.ID, got.Revision, true))
	kept := reopenSame(t, dir, rec.ID, ptr(snapshot(t, s, rec.ID)))
	assert.Equal(t, Unverified, snapshot(t, kept, rec.ID).Recording.Validation, "quick keep does not validate")
	assert.False(t, snapshot(t, kept, rec.ID).Recording.NonSpeech)
}

func TestAnnotateIfRevision_RefusesEditsWithoutAnInstruction(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, heardText)
	before := snapshot(t, s, rec.ID)
	data := fileBytes(t, metadataPath(dir, rec.ID))
	for name, e := range map[string]Edit{
		"empty":                        {},
		"empty correction":             {Verdict: Correct},
		"correct text without Correct": {Verdict: Accept, CorrectText: spokenText},
		"correct text alone":           {CorrectText: spokenText},
		"clear non-speech of speech":   {Verdict: ClearNonSpeech},
		"unknown verdict":              {Verdict: ClearNonSpeech + 1},
		"unknown confirmation":         {Verdict: Accept, Confirm: ConfirmClearSpeakers + 1},
		"correction over the bound":    {Verdict: Correct, CorrectText: strings.Repeat("x", correctTextLimit+1)},
		"correction not UTF-8":         {Verdict: Correct, CorrectText: "turn \xff off"},
	} {
		_, err := s.AnnotateIfRevision(rec.ID, before.Revision, &e)
		require.ErrorIs(t, err, ErrInvalid, name)
		assert.Equal(t, data, fileBytes(t, metadataPath(dir, rec.ID)), name)
		assert.Equal(t, before, snapshot(t, s, rec.ID), name)
	}
}

func TestAnnotateIfRevision_CorrectionAtTheBound(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, heardText)
	text := strings.Repeat("é", correctTextLimit/2)
	got := edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: text})
	assert.Equal(t, text, got.Recording.CorrectText)
}

func TestAnnotateIfRevision_ClearNonSpeechRestoresNothing(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	rec := save(t, s, heardText)
	edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: spokenText, AddSpeakers: []string{anna.ID}})
	edit(t, s, rec.ID, &Edit{Verdict: MarkNonSpeech, Confirm: ConfirmClearSpeakers})
	marked := snapshot(t, s, rec.ID)
	require.NoError(t, s.SetKeepIfRevision(rec.ID, marked.Revision, false))

	got := edit(t, s, rec.ID, &Edit{Verdict: ClearNonSpeech})

	r := got.Recording
	assert.Equal(t, Unverified, r.Validation)
	assert.False(t, r.NonSpeech)
	assert.False(t, r.TranscriptionError)
	assert.Empty(t, r.CorrectText, "the earlier correction is not restored")
	assert.Empty(t, r.Profiles, "the cleared speakers are not restored")
	assert.True(t, r.Keep, "clearing non-speech is a direct annotation")
	assert.Equal(t, marked.Recording.At, r.At)
	reopenSame(t, dir, rec.ID, &got)
}

func TestAnnotateIfRevision_WordsReplaceNonSpeechAsACorrection(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, heardText)
	edit(t, s, rec.ID, &Edit{Verdict: MarkNonSpeech})
	got := edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: spokenText})
	assert.Equal(t, Corrected, got.Recording.Validation)
	assert.Equal(t, spokenText, got.Recording.CorrectText)
	assert.False(t, got.Recording.NonSpeech)
}

// The acceptance example of ticket R1: correct, release, restart.
func TestAnnotateIfRevision_ReleasedCorrectionKeepsItsAgeThroughRestartAndExpiry(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	rec := save(t, s, heardText)
	first := snapshot(t, s, rec.ID)
	corrected := edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: spokenText})
	require.NoError(t, s.SetKeepIfRevision(rec.ID, corrected.Revision, false))
	released := snapshot(t, s, rec.ID)

	reopened, c := openStore(t, dir)
	got := snapshot(t, reopened, rec.ID)
	assert.Equal(t, released, got)
	assert.False(t, got.Recording.Keep)
	assert.Equal(t, Corrected, got.Recording.Validation)
	assert.Equal(t, spokenText, got.Recording.CorrectText)
	assert.Equal(t, first.Recording.At, got.Recording.At)

	for _, stale := range []string{first.Revision, corrected.Revision} {
		_, err := reopened.AnnotateIfRevision(rec.ID, stale, &Edit{Verdict: Accept})
		require.ErrorIs(t, err, ErrConflict, "a stale edit cannot re-keep a released recording")
	}
	assert.Equal(t, released, snapshot(t, reopened, rec.ID))

	c.advance(first.Recording.At.Sub(start) + Retention)
	require.NoError(t, reopened.Collect())
	assert.Contains(t, ids(t, reopened), rec.ID, "exactly seven days old is not expired")
	c.advance(time.Nanosecond)
	require.NoError(t, reopened.Collect())
	assert.NotContains(t, ids(t, reopened), rec.ID, "cleanup uses the original age")
	_, err := reopened.AnnotateIfRevision(rec.ID, released.Revision, &Edit{Verdict: Accept})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestAnnotateIfRevision_CompetingEditsOneWins(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, heardText)
	old := snapshot(t, s, rec.ID)
	edits := []Edit{{Verdict: Accept}, {Verdict: Correct, CorrectText: spokenText}}
	results := make([]error, len(edits))
	var wg sync.WaitGroup
	for i := range edits {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = s.AnnotateIfRevision(rec.ID, old.Revision, &edits[i])
		}(i)
	}
	wg.Wait()
	won, wins := -1, 0
	for i, err := range results {
		if err == nil {
			won, wins = i, wins+1
			continue
		}
		require.ErrorIs(t, err, ErrConflict)
	}
	require.Equal(t, 1, wins, "exactly one edit wins")
	want := map[int]Validation{0: Accepted, 1: Corrected}
	assert.Equal(t, want[won], snapshot(t, s, rec.ID).Recording.Validation)
}

func TestAnnotateIfRevision_RetentionAndEditInterleave(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	rec := save(t, s, heardText)
	old := snapshot(t, s, rec.ID)
	require.NoError(t, s.SetKeepIfRevision(rec.ID, old.Revision, true))
	_, err := s.AnnotateIfRevision(rec.ID, old.Revision, &Edit{Verdict: Accept})
	require.ErrorIs(t, err, ErrConflict, "a retention change invalidates the revision an edit holds")
	_, err = s.AnnotateIfRevision(rec.ID, "", &Edit{Verdict: Accept})
	require.ErrorIs(t, err, ErrConflict, "a missing revision is never unconditional")
	_, err = s.AnnotateIfRevision("20261125T153000Z-00000000", old.Revision, &Edit{Verdict: Accept})
	require.ErrorIs(t, err, ErrNotFound)
	_, err = s.AnnotateIfRevision("../x", old.Revision, &Edit{Verdict: Accept})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestAnnotateIfRevision_AssignmentNeedsValidation(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	ben := addProfile(t, s, "Ben")
	rec := save(t, s, heardText)
	before := snapshot(t, s, rec.ID)

	_, err := s.AnnotateIfRevision(rec.ID, before.Revision, &Edit{AddSpeakers: []string{anna.ID}})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Equal(t, before, snapshot(t, s, rec.ID))

	got := edit(t, s, rec.ID, &Edit{Verdict: Accept, AddSpeakers: []string{anna.ID, ben.ID, anna.ID}})
	assert.Equal(t, Accepted, got.Recording.Validation)
	assert.Equal(t, []Profile{anna, ben}, got.Recording.Profiles)
	reopenSame(t, dir, rec.ID, &got)
}

func TestAnnotateIfRevision_MultipleSpeakersAndDirectRemoval(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	ben := addProfile(t, s, "Ben")
	cleo := addProfile(t, s, "Cleo")
	rec := save(t, s, heardText)
	edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: spokenText, AddSpeakers: []string{anna.ID, ben.ID}})

	swapped := edit(t, s, rec.ID, &Edit{AddSpeakers: []string{cleo.ID}, RemoveSpeakers: []string{anna.ID}})
	assert.Equal(t, []Profile{ben, cleo}, swapped.Recording.Profiles)
	assert.Equal(t, Corrected, swapped.Recording.Validation, "speaker edits leave validation alone")
	assert.Equal(t, spokenText, swapped.Recording.CorrectText)

	require.NoError(t, s.SetKeepIfRevision(rec.ID, swapped.Revision, false))
	removed := edit(t, s, rec.ID, &Edit{RemoveSpeakers: []string{ben.ID, anna.ID}})
	assert.Equal(t, []Profile{cleo}, removed.Recording.Profiles, "removing an unassigned speaker is no change")
	assert.True(t, removed.Recording.Keep, "a direct removal keeps")
	assert.Equal(t, spokenText, removed.Recording.CorrectText)
	reopenSame(t, dir, rec.ID, &removed)
}

func TestAnnotateIfRevision_RefusesBadSpeakersAtomically(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	gone := addProfile(t, s, "Gone")
	rec := save(t, s, heardText)
	before := snapshot(t, s, rec.ID)
	require.NoError(t, s.DeleteProfile(gone.ID))
	require.Equal(t, before, snapshot(t, s, rec.ID), "a profile change does not touch the recording")
	data := fileBytes(t, metadataPath(dir, rec.ID))
	tooMany := make([]string, MaxProfiles+1)
	for i := range tooMany {
		tooMany[i] = anna.ID
	}
	for name, e := range map[string]Edit{
		"deleted profile":    {Verdict: Accept, AddSpeakers: []string{anna.ID, gone.ID}},
		"unknown profile":    {Verdict: Accept, AddSpeakers: []string{"0123456789abcdef"}},
		"malformed add":      {Verdict: Accept, AddSpeakers: []string{"Anna"}},
		"malformed removal":  {Verdict: Accept, RemoveSpeakers: []string{"../x"}},
		"add and remove":     {Verdict: Accept, AddSpeakers: []string{anna.ID}, RemoveSpeakers: []string{anna.ID}},
		"too many additions": {Verdict: Accept, AddSpeakers: tooMany},
		"too many removals":  {Verdict: Accept, RemoveSpeakers: tooMany},
	} {
		_, err := s.AnnotateIfRevision(rec.ID, before.Revision, &e)
		require.ErrorIs(t, err, ErrInvalid, name)
		assert.Equal(t, data, fileBytes(t, metadataPath(dir, rec.ID)), name)
		assert.Equal(t, before, snapshot(t, s, rec.ID), "%s: validation is not applied without the assignment", name)
	}
}

func TestAnnotateIfRevision_EveryProfileAtTheBound(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	all := make([]string, 0, MaxProfiles)
	for i := range MaxProfiles {
		all = append(all, addProfile(t, s, fmt.Sprintf("P%d", i)).ID)
	}
	rec := save(t, s, heardText)
	got := edit(t, s, rec.ID, &Edit{Verdict: Accept, AddSpeakers: all})
	assert.Len(t, got.Recording.Profiles, MaxProfiles)
}

func TestAnnotateIfRevision_NonSpeechAndSpeakers(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	ben := addProfile(t, s, "Ben")
	rec := save(t, s, heardText)
	assigned := edit(t, s, rec.ID, &Edit{Verdict: Accept, AddSpeakers: []string{anna.ID, ben.ID}})
	data := fileBytes(t, metadataPath(dir, rec.ID))

	_, err := s.AnnotateIfRevision(rec.ID, assigned.Revision, &Edit{Verdict: MarkNonSpeech})
	require.ErrorIs(t, err, ErrUnconfirmed)
	assert.Equal(t, data, fileBytes(t, metadataPath(dir, rec.ID)), "an unconfirmed clearing changes nothing")
	assert.Equal(t, assigned, snapshot(t, s, rec.ID))

	cleared := edit(t, s, rec.ID, &Edit{Verdict: MarkNonSpeech, Confirm: ConfirmClearSpeakers})
	assert.True(t, cleared.Recording.NonSpeech)
	assert.Empty(t, cleared.Recording.Profiles)
	_, err = s.AnnotateIfRevision(rec.ID, assigned.Revision, &Edit{Verdict: MarkNonSpeech, Confirm: ConfirmClearSpeakers})
	require.ErrorIs(t, err, ErrConflict, "a stale confirmation changes nothing")

	_, err = s.AnnotateIfRevision(rec.ID, cleared.Revision, &Edit{AddSpeakers: []string{anna.ID}})
	require.ErrorIs(t, err, ErrInvalid, "non-speech takes no new speaker")
	assert.Equal(t, cleared, snapshot(t, s, rec.ID))
	reopenSame(t, dir, rec.ID, &cleared)
}

func TestAnnotateIfRevision_RemovingEverySpeakerNeedsNoConfirmation(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	anna := addProfile(t, s, "Anna")
	rec := save(t, s, "")
	edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: spokenText, AddSpeakers: []string{anna.ID}})
	got := edit(t, s, rec.ID, &Edit{Verdict: MarkNonSpeech, RemoveSpeakers: []string{anna.ID}})
	assert.Equal(t, Accepted, got.Recording.Validation, "the original was empty")
	assert.True(t, got.Recording.NonSpeech)
	assert.Empty(t, got.Recording.Profiles)
}

func TestAnnotateIfRevision_ProfileChangesLeaveRecordingsAlone(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	ben := addProfile(t, s, "Ben")
	rec := save(t, s, heardText)
	assigned := edit(t, s, rec.ID, &Edit{Verdict: Correct, CorrectText: spokenText, AddSpeakers: []string{anna.ID, ben.ID}})
	require.NoError(t, s.SetKeepIfRevision(rec.ID, assigned.Revision, false))
	released := snapshot(t, s, rec.ID)
	data := fileBytes(t, metadataPath(dir, rec.ID))

	require.NoError(t, s.RenameProfile(anna.ID, "Annabel"))
	require.NoError(t, s.DeleteProfile(ben.ID))

	got := snapshot(t, s, rec.ID)
	assert.Equal(t, released.Revision, got.Revision)
	assert.False(t, got.Recording.Keep)
	assert.Equal(t, released.Recording.At, got.Recording.At)
	assert.Equal(t, []Profile{{ID: anna.ID, Name: "Annabel"}}, got.Recording.Profiles)
	assert.Equal(t, data, fileBytes(t, metadataPath(dir, rec.ID)))
	reopenSame(t, dir, rec.ID, &got)
	require.NoError(t, s.SetKeepIfRevision(rec.ID, released.Revision, false), "the revision still holds")
}

func TestAnnotateIfRevision_FailedWriteChangesNothing(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	rec := save(t, s, heardText)
	before := snapshot(t, s, rec.ID)
	data := fileBytes(t, metadataPath(dir, rec.ID))
	audio := fileBytes(t, filepath.Join(dir, rec.ID+opusSuffix))
	indexBytes := s.byID[rec.ID].jsonBytes
	s.write = func(string, []byte) error { return errors.New("injected write failure") }

	_, err := s.AnnotateIfRevision(rec.ID, before.Revision, &Edit{Verdict: Correct, CorrectText: spokenText, AddSpeakers: []string{anna.ID}})

	require.Error(t, err)
	assert.Equal(t, data, fileBytes(t, metadataPath(dir, rec.ID)))
	assert.Equal(t, audio, fileBytes(t, filepath.Join(dir, rec.ID+opusSuffix)))
	assert.Equal(t, indexBytes, s.byID[rec.ID].jsonBytes)
	assert.False(t, s.byID[rec.ID].keep)
	assert.Equal(t, before, snapshot(t, s, rec.ID))
	reopenSame(t, dir, rec.ID, &before)
}

func TestAnnotateIfRevision_GrowthUpToTheCapWithoutEviction(t *testing.T) {
	e := Edit{Verdict: Correct, CorrectText: spokenText}
	measure := t.TempDir()
	m, _ := openStore(t, measure)
	mrec := save(t, m, heardText)
	sizeBefore := recordingBytes(t, measure, mrec)
	edit(t, m, mrec.ID, &e)
	growth := recordingBytes(t, measure, mrec) - sizeBefore
	require.Positive(t, growth)

	for _, slack := range []int64{0, -1} {
		t.Run(fmt.Sprint(slack), func(t *testing.T) {
			dir := t.TempDir()
			s, c := openStore(t, dir)
			older := save(t, s, "older")
			c.advance(time.Minute)
			rec := save(t, s, heardText)
			s.maxBytes = recordingBytes(t, dir, older) + recordingBytes(t, dir, rec) + growth + slack
			before := snapshot(t, s, rec.ID)

			_, err := s.AnnotateIfRevision(rec.ID, before.Revision, &e)

			if slack == 0 {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrFull)
				assert.Equal(t, before, snapshot(t, s, rec.ID))
			}
			assert.Equal(t, []string{rec.ID, older.ID}, ids(t, s), "an edit never evicts")
		})
	}
}

// Legacy fixtures are read without rewriting them, and each keeps its
// effective retention and its speakers.
func TestOpen_ReadsEachLegacyReviewState(t *testing.T) {
	const at = `"at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai"`
	const v1 = `"version":1,"revision":"` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + `",`
	for _, tc := range []struct {
		name       string
		data       string
		validation Validation
		nonSpeech  bool
		keep       bool
		correct    string
		speakers   int
	}{
		{"pre-annotation", `{` + at + `,"transcript":"old","keep":false}`, Unverified, false, false, "", 0},
		{"unverified empty original", `{` + at + `,"transcript":"","keep":false,"transcriptionError":false,"correctText":"","profiles":[]}`, Unverified, false, false, "", 0},
		{"legacy correction", `{` + at + `,"transcript":"old","keep":false,"transcriptionError":true,"correctText":"new","profiles":[]}`, Corrected, false, true, "new", 0},
		{"legacy flagged empty", `{` + at + `,"transcript":"old","keep":false,"transcriptionError":true,"correctText":"","profiles":[]}`, Corrected, true, true, "", 0},
		{"legacy assigned non-speech", `{` + at + `,"transcript":"old","keep":true,"transcriptionError":true,"correctText":"","profiles":[%q]}`, Corrected, true, true, "", 1},
		{"legacy assigned unverified", `{` + at + `,"transcript":"old","keep":false,"transcriptionError":false,"correctText":"","profiles":[%q]}`, Unverified, false, false, "", 1},
		{"version 1 released correction", `{` + v1 + at + `,"transcript":"old","keep":false,"transcriptionError":true,"correctText":"new","profiles":[]}`, Corrected, false, false, "new", 0},
		{"version 1 kept", `{` + v1 + at + `,"transcript":"","keep":true,"transcriptionError":false,"correctText":"","profiles":[]}`, Unverified, false, true, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			first, _ := openStore(t, dir)
			anna := addProfile(t, first, "Anna")
			data := []byte(tc.data)
			if strings.Contains(tc.data, "%q") {
				data = []byte(fmt.Sprintf(tc.data, anna.ID))
			}
			plantPair(t, dir, plantedCorruptID, data)

			s, _ := openStore(t, dir)
			got := snapshot(t, s, plantedCorruptID)
			r := got.Recording
			assert.Equal(t, tc.validation, r.Validation)
			assert.Equal(t, tc.validation == Corrected, r.TranscriptionError)
			assert.Equal(t, tc.nonSpeech, r.NonSpeech)
			assert.Equal(t, tc.keep, r.Keep)
			assert.Equal(t, tc.correct, r.CorrectText)
			assert.Len(t, r.Profiles, tc.speakers)
			requireParity(t, s, plantedCorruptID)
			assert.Equal(t, data, fileBytes(t, metadataPath(dir, plantedCorruptID)), "reading never rewrites")
			reopenSame(t, dir, plantedCorruptID, &got)
		})
	}
}

func TestAnnotateIfRevision_LegacyAssignedNonSpeechSurvivesUnrelatedChanges(t *testing.T) {
	dir := t.TempDir()
	first, _ := openStore(t, dir)
	anna := addProfile(t, first, "Anna")
	ben := addProfile(t, first, "Ben")
	plantPair(t, dir, plantedCorruptID, []byte(fmt.Sprintf(
		`{"at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"old","keep":false,"transcriptionError":true,"correctText":"","profiles":[%q,%q]}`,
		anna.ID, ben.ID)))
	s, _ := openStore(t, dir)
	legacy := snapshot(t, s, plantedCorruptID)
	require.True(t, legacy.Recording.NonSpeech)

	require.NoError(t, s.SetKeepIfRevision(plantedCorruptID, legacy.Revision, false))
	released := reopenSame(t, dir, plantedCorruptID, ptr(snapshot(t, s, plantedCorruptID)))
	got := snapshot(t, released, plantedCorruptID)
	assert.False(t, got.Recording.Keep)
	assert.Equal(t, []Profile{anna, ben}, got.Recording.Profiles, "release keeps legacy speakers")
	assert.True(t, got.Recording.NonSpeech)

	_, err := released.AnnotateIfRevision(plantedCorruptID, got.Revision, &Edit{AddSpeakers: []string{addProfile(t, released, "Cleo").ID}})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = released.AnnotateIfRevision(plantedCorruptID, got.Revision, &Edit{Verdict: MarkNonSpeech})
	require.ErrorIs(t, err, ErrUnconfirmed, "re-asserting non-speech still asks before clearing")
	assert.Equal(t, got, snapshot(t, released, plantedCorruptID))

	removed := edit(t, released, plantedCorruptID, &Edit{RemoveSpeakers: []string{anna.ID}})
	assert.Equal(t, []Profile{ben}, removed.Recording.Profiles, "a direct removal leaves the other legacy speaker")
	assert.True(t, removed.Recording.Keep)
	assert.True(t, removed.Recording.NonSpeech)
	assert.Equal(t, legacy.Recording.At, removed.Recording.At)

	speech := edit(t, released, plantedCorruptID, &Edit{Verdict: ClearNonSpeech})
	assert.Equal(t, Unverified, speech.Recording.Validation)
	assert.Equal(t, []Profile{ben}, speech.Recording.Profiles, "clearing non-speech keeps compatible legacy speakers")
	reopenSame(t, dir, plantedCorruptID, &speech)
}

// The unversioned facade keeps its behaviour but never erases what only the
// conditional operations can set.
func TestAnnotate_UnversionedWritesPreserveAcceptance(t *testing.T) {
	dir := t.TempDir()
	s, _ := openStore(t, dir)
	anna := addProfile(t, s, "Anna")
	rec := save(t, s, heardText)
	accepted := edit(t, s, rec.ID, &Edit{Verdict: Accept})

	require.NoError(t, s.Annotate(rec.ID, Annotation{Keep: false, Profiles: []string{anna.ID}}))
	got := snapshot(t, s, rec.ID)
	assert.Equal(t, Accepted, got.Recording.Validation)
	assert.False(t, got.Recording.Keep)
	assert.Equal(t, []Profile{anna}, got.Recording.Profiles)
	assert.NotEqual(t, accepted.Revision, got.Revision)

	require.NoError(t, s.SetKeep(rec.ID, true))
	assert.Equal(t, Accepted, snapshot(t, s, rec.ID).Recording.Validation)

	require.NoError(t, s.Annotate(rec.ID, Annotation{TranscriptionError: true, CorrectText: spokenText}))
	flagged := snapshot(t, s, rec.ID)
	assert.Equal(t, Corrected, flagged.Recording.Validation)
	assert.Equal(t, spokenText, flagged.Recording.CorrectText)

	require.NoError(t, s.Annotate(rec.ID, Annotation{Keep: true}))
	assert.Equal(t, Unverified, snapshot(t, s, rec.ID).Recording.Validation, "turning the flag off clears a correction, as before")
	reopenSame(t, dir, rec.ID, ptr(snapshot(t, s, rec.ID)))
}

func TestAnnotateIfRevision_RacesCaptureAndCollection(t *testing.T) {
	dir := t.TempDir()
	s, c := openStore(t, dir)
	target := save(t, s, heardText)
	edit(t, s, target.ID, &Edit{Verdict: Accept})
	for range 4 {
		save(t, s, "expiring")
	}
	c.advance(Retention + time.Hour)

	const rounds = 40
	var wg sync.WaitGroup
	var mu sync.Mutex
	var wins, conflicts int
	for w := range 3 {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range rounds {
				current, err := s.Snapshot(target.ID)
				if !assert.NoError(t, err) {
					return
				}
				e := Edit{Verdict: Correct, CorrectText: fmt.Sprintf("%s %d %d", spokenText, w, i)}
				_, err = s.AnnotateIfRevision(target.ID, current.Revision, &e)
				mu.Lock()
				switch {
				case err == nil:
					wins++
				case errors.Is(err, ErrConflict):
					conflicts++
				default:
					assert.NoError(t, err)
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range rounds {
			assert.NoError(t, s.Save(wav(t, halfSecond), sourceOpenAI, "captured"))
		}
	}()
	go func() {
		defer wg.Done()
		for range rounds {
			assert.NoError(t, s.Collect())
		}
	}()
	wg.Wait()

	assert.Equal(t, 3*rounds, wins+conflicts)
	assert.Positive(t, wins)
	got := snapshot(t, s, target.ID)
	assert.True(t, got.Recording.Keep)
	assert.Equal(t, Corrected, got.Recording.Validation)
	assert.True(t, strings.HasPrefix(got.Recording.CorrectText, spokenText))
	_, total, err := s.List("", 0)
	require.NoError(t, err)
	assert.Equal(t, 1+rounds, total, "the expired recordings went and every capture stayed")
	reopenSame(t, dir, target.ID, &got)
}

// A version 2 file whose review fields disagree is skipped like any other
// unusable pair: it is never listed, edited or rewritten.
func TestOpen_SkipsInconsistentValidation(t *testing.T) {
	const head = `{"version":%d,"revision":"` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" +
		`","at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"old","keep":false,`
	for name, tc := range map[string]struct {
		version int
		tail    string
	}{
		"flag without correction":      {2, `"transcriptionError":true,"correctText":"new","profiles":[],"validation":"accepted"}`},
		"correction without flag":      {2, `"transcriptionError":false,"correctText":"","profiles":[],"validation":"corrected"}`},
		"correct text when unverified": {2, `"transcriptionError":false,"correctText":"new","profiles":[],"validation":"unverified"}`},
		"unknown validation":           {2, `"transcriptionError":false,"correctText":"","profiles":[],"validation":"maybe"}`},
		"numeric validation":           {2, `"transcriptionError":false,"correctText":"","profiles":[],"validation":1}`},
		"missing validation":           {2, `"transcriptionError":false,"correctText":"","profiles":[]}`},
		"null validation":              {2, `"transcriptionError":false,"correctText":"","profiles":[],"validation":null}`},
		"case-variant null validation": {2, `"transcriptionError":false,"correctText":"","profiles":[],"validation":"accepted","Validation":null}`},
		"version 1 with validation":    {1, `"transcriptionError":false,"correctText":"","profiles":[],"validation":"accepted"}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			data := []byte(fmt.Sprintf(head, tc.version) + tc.tail)
			plantPair(t, dir, plantedCorruptID, data)
			s, _ := openStore(t, dir)
			assert.NotContains(t, ids(t, s), plantedCorruptID)
			_, err := s.AnnotateIfRevision(plantedCorruptID, strings.Repeat("0", 64), &Edit{Verdict: Accept})
			require.ErrorIs(t, err, ErrNotFound)
			assert.Equal(t, data, fileBytes(t, metadataPath(dir, plantedCorruptID)))
		})
	}
}

// Upgrading a version 1 file adds the validation field. At the metadata
// bound that growth is refused and the file stays as it was.
func TestAnnotateIfRevision_UpgradeAtTheMetadataBoundIsRefused(t *testing.T) {
	const limit = 7 << 20
	dir := t.TempDir()
	prefix := `{"version":1,"revision":"` + strings.Repeat("a", 64) + `","at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"`
	suffix := `","keep":true,"transcriptionError":false,"correctText":"","profiles":[]}`
	data := []byte(prefix + strings.Repeat("x", limit-len(prefix)-len(suffix)) + suffix)
	require.Len(t, data, limit)
	plantPair(t, dir, plantedCorruptID, data)
	s, _ := openStore(t, dir)
	before := snapshot(t, s, plantedCorruptID)

	_, err := s.AnnotateIfRevision(plantedCorruptID, before.Revision, &Edit{Verdict: Accept})
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorIs(t, s.SetKeepIfRevision(plantedCorruptID, before.Revision, true), ErrInvalid)

	assert.Equal(t, data, fileBytes(t, metadataPath(dir, plantedCorruptID)))
	assert.Equal(t, before, snapshot(t, s, plantedCorruptID))
}

// A version 1 file upgrades on its next successful write, whichever writer
// makes it, and keeps its derived review state and age.
func TestOpen_Version1UpgradesOnTheNextWrite(t *testing.T) {
	const planted = `{"version":1,"revision":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",` +
		`"at":"2026-11-25T12:00:00Z","durationMs":500,"source":"openai","transcript":"old","keep":false,` +
		`"transcriptionError":true,"correctText":"new","profiles":[]}`
	for _, tc := range []struct {
		name  string
		write func(s *Store, revision string) error
	}{
		{"conditional", func(s *Store, revision string) error { return s.SetKeepIfRevision(plantedCorruptID, revision, true) }},
		{"unversioned", func(s *Store, _ string) error { return s.SetKeep(plantedCorruptID, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			plantPair(t, dir, plantedCorruptID, []byte(planted))
			s, _ := openStore(t, dir)
			before := snapshot(t, s, plantedCorruptID)

			require.NoError(t, tc.write(s, before.Revision))

			var stored struct {
				Version    int        `json:"version"`
				Revision   string     `json:"revision"`
				Validation Validation `json:"validation"`
			}
			require.NoError(t, json.Unmarshal(fileBytes(t, metadataPath(dir, plantedCorruptID)), &stored))
			assert.Equal(t, metadataVersion, stored.Version)
			assert.Equal(t, Corrected, stored.Validation)
			assert.NotEqual(t, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", stored.Revision)
			readMetadata(t, metadataPath(dir, plantedCorruptID))

			after := snapshot(t, s, plantedCorruptID)
			assert.NotEqual(t, before.Revision, after.Revision)
			assert.True(t, after.Recording.Keep)
			assert.Equal(t, Corrected, after.Recording.Validation)
			assert.Equal(t, "new", after.Recording.CorrectText)
			assert.Equal(t, before.Recording.At, after.Recording.At)
			reopenSame(t, dir, plantedCorruptID, &after)
		})
	}
}
