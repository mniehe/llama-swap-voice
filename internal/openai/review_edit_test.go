package openai

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mniehe/llama-swap-voice/internal/recordings"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reviewToken(t *testing.T, store *recordings.Store, id string) string {
	t.Helper()
	snap, err := store.Snapshot(id)
	require.NoError(t, err)
	return snap.Revision
}

func TestReviewEditor_ShowsValidationWithoutProfiles(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	path := recordingsPath + "/" + id
	check := func(want string) {
		t.Helper()
		for _, target := range []string{path, recordingsPath + "/review?id=" + id} {
			resp := h.get(target)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Contains(t, string(readBody(t, resp)), "Validation: "+want, target)
		}
	}
	check("unverified")
	for _, step := range []struct{ action, want string }{
		{"action=accept", "accepted"},
		{"action=correct&correctText=corrected", "corrected"},
		{"action=mark-nonspeech&confirm=true", "corrected"},
		{"action=clear-nonspeech", "unverified"},
	} {
		resp := postRecordingForm(t, h, path, step.action+"&revision="+reviewToken(t, store, id))
		require.Equal(t, http.StatusSeeOther, resp.StatusCode)
		check(step.want)
	}
}

func TestReviewEdit_RejectsWhitespaceOnlyCorrections(t *testing.T) {
	for _, kind := range []string{"correct", "speaker"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			id := plantRecordings(t, dir, 1)[0]
			h, store := newRecordingHarnessIn(t, dir, recordedText)
			person := addProfile(t, store, "Anna")
			before, err := store.Snapshot(id)
			require.NoError(t, err)
			action := "action=correct&correctText=+%09%E3%80%80"
			if kind == "speaker" {
				action = "action=add-speaker&verdict=correct&profile=" + person.ID + "&correctText=+%0D%0A"
			}
			resp := postRecordingForm(t, h, recordingsPath+"/"+id, action+"&revision="+before.Revision)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			after, readErr := store.Snapshot(id)
			require.NoError(t, readErr)
			assert.Equal(t, before, after)
		})
	}
}

func TestReviewKeep_RejectsOtherIntent(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	token := reviewToken(t, store, id)
	resp := postRecordingForm(t, h, recordingsPath+"/"+id+"/keep", "keep=true&action=accept&revision="+token)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	snap, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.False(t, snap.Recording.Keep)
	assert.Equal(t, token, snap.Revision)
}

func TestReviewProfiles_ManagementPreservesRecording(t *testing.T) {
	dir := t.TempDir()
	ids := plantRecordings(t, dir, 1)
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	id := ids[0]
	require.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, profilesPath, "name=Anna").StatusCode)
	profile := store.Profiles()[0]
	require.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, recordingsPath+"/"+id, "action=add-speaker&verdict=accept&profile="+profile.ID+"&revision="+reviewToken(t, store, id)).StatusCode)
	before, err := store.Snapshot(id)
	require.NoError(t, err)
	audio, err := os.ReadFile(filepath.Join(dir, id+".opus"))
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, profilesPath+"/"+profile.ID+"/rename", "name=Annabel").StatusCode)
	require.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, profilesPath+"/"+profile.ID+"/delete", "confirm=true").StatusCode)
	after, err := store.Snapshot(id)
	require.NoError(t, err)
	gotAudio, err := os.ReadFile(filepath.Join(dir, id+".opus"))
	require.NoError(t, err)
	assert.Equal(t, audio, gotAudio)
	assert.Equal(t, before.Recording.At, after.Recording.At)
	assert.Equal(t, before.Recording.Keep, after.Recording.Keep)
	assert.Equal(t, before.Revision, after.Revision)
	assert.Equal(t, before.Recording.Transcript, after.Recording.Transcript)
	assert.Empty(t, after.Recording.Profiles)
}

func TestReviewEdit_ExpiredTargetReturnsNotFound(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	store, err := recordings.Open(dir, func() time.Time { return clockStart.Add(8 * 24 * time.Hour) }, discardLogger())
	require.NoError(t, err)
	h := newHarness(t, serveTranscript(t, recordedText))
	h.service = New(h.pipeline, discardLogger(), WithRecordings(store, nil))
	h.server.Config.Handler = h.service.Handler()
	for _, path := range []string{recordingsPath + "/" + id, recordingsPath + "/" + id + "/keep"} {
		body := "action=accept&revision=old"
		if strings.HasSuffix(path, "/keep") {
			body = "keep=true&revision=old"
		}
		assert.Equal(t, http.StatusNotFound, postRecordingForm(t, h, path, body).StatusCode)
	}
}

func TestReviewEdit_EmptyOriginalNeedsExplicitNonSpeech(t *testing.T) {
	dir := t.TempDir()
	id := plantTranscript(t, dir, "")
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	initial, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.Equal(t, recordings.Unverified, initial.Recording.Validation)
	assert.False(t, initial.Recording.NonSpeech)
	page := fetchRecordingPage(t, h, id)
	assert.NotContains(t, page, "Accept original</button>", "empty originals need deliberate non-speech")
	path := recordingsPath + "/" + id
	assert.Equal(t, http.StatusBadRequest, postRecordingForm(t, h, path, "action=accept&revision="+initial.Revision).StatusCode)
	assert.Equal(t, http.StatusBadRequest, postRecordingForm(t, h, path, "action=correct&correctText=&revision="+initial.Revision).StatusCode)
	assert.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, path, "action=mark-nonspeech&confirm=true&revision="+initial.Revision).StatusCode)
	got, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.Equal(t, recordings.Accepted, got.Recording.Validation)
	assert.True(t, got.Recording.NonSpeech)
	assert.True(t, got.Recording.Keep)
}

func TestReviewEdit_ReleaseSurvivesRestartAndCrossClipConflicts(t *testing.T) {
	dir := t.TempDir()
	ids := plantRecordings(t, dir, 2)
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	id, other := ids[0], ids[1]
	original, err := store.Snapshot(id)
	require.NoError(t, err)
	path := recordingsPath + "/" + id
	token := reviewToken(t, store, other)
	assert.Equal(t, http.StatusConflict, postRecordingForm(t, h, path, "action=accept&revision="+token).StatusCode)
	assert.Equal(t, http.StatusConflict, postRecordingForm(t, h, path+"/keep", "keep=true&revision="+token).StatusCode)
	assert.Equal(t, http.StatusNotFound, postRecordingForm(t, h, recordingsPath+"/20261125T153000Z-deadbeef/keep", "keep=true").StatusCode)
	assert.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, path, "action=correct&correctText=hello&revision="+original.Revision).StatusCode)
	corrected, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.True(t, corrected.Recording.Keep)
	assert.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, path+"/keep", "keep=false&revision="+corrected.Revision).StatusCode)
	reopened, err := recordings.Open(dir, steppingClock(), discardLogger())
	require.NoError(t, err)
	got, err := reopened.Snapshot(id)
	require.NoError(t, err)
	assert.False(t, got.Recording.Keep)
	assert.Equal(t, "hello", got.Recording.CorrectText)
	assert.Equal(t, original.Recording.Transcript, got.Recording.Transcript)
	assert.Equal(t, original.Recording.At, got.Recording.At)
}

func TestReviewEdit_SpeakersNonSpeechAndStaleConfirmation(t *testing.T) {
	dir := t.TempDir()
	ids := plantRecordings(t, dir, 1)
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	anna := addProfile(t, store, "Anna")
	ben := addProfile(t, store, "Ben")
	id := ids[0]
	path := recordingsPath + "/" + id
	send := func(action string) *http.Response {
		t.Helper()
		snap, err := store.Snapshot(id)
		require.NoError(t, err)
		return postRecordingForm(t, h, path, action+"&revision="+snap.Revision)
	}
	assert.Equal(t, http.StatusBadRequest, send("action=add-speaker&profile="+anna.ID).StatusCode)
	assert.Equal(t, http.StatusSeeOther, send("action=add-speaker&profile="+anna.ID+"&verdict=correct&correctText=corrected").StatusCode)
	assert.Equal(t, http.StatusSeeOther, send("action=add-speaker&profile="+ben.ID).StatusCode)
	before, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.Equal(t, recordings.Corrected, before.Recording.Validation)
	assert.Len(t, before.Recording.Profiles, 2)
	page := fetchRecordingPage(t, h, id)
	assert.Less(t, strings.Index(page, "corrected"), strings.Index(page, "planted 0"))
	assert.Contains(t, page, "removes assigned speakers")
	assert.Equal(t, http.StatusBadRequest, send("action=mark-nonspeech").StatusCode)
	afterCancel, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.Equal(t, before, afterCancel)
	assert.Equal(t, http.StatusSeeOther, send("action=remove-speaker&profile="+ben.ID).StatusCode)
	stale := postRecordingForm(t, h, path, "action=mark-nonspeech&confirm=true&revision="+before.Revision)
	assert.Equal(t, http.StatusConflict, stale.StatusCode)
	assert.Equal(t, http.StatusSeeOther, send("action=mark-nonspeech&confirm=true").StatusCode)
	marked, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.True(t, marked.Recording.NonSpeech)
	assert.Empty(t, marked.Recording.Profiles)
	assert.True(t, marked.Recording.Keep)
	assert.Equal(t, http.StatusSeeOther, send("action=clear-nonspeech").StatusCode)
	cleared, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.Equal(t, recordings.Unverified, cleared.Recording.Validation)
	assert.True(t, cleared.Recording.Keep)
	assert.Empty(t, cleared.Recording.Profiles)
	assert.Equal(t, http.StatusBadRequest, send("action=correct&correctText=").StatusCode)
}

func TestReviewProfiles_DeleteNeedsConfirmation(t *testing.T) {
	dir := t.TempDir()
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	profile := addProfile(t, store, "Ada")
	path := profilesPath + "/" + profile.ID + "/delete"
	assert.Equal(t, http.StatusBadRequest, postRecordingForm(t, h, path, "").StatusCode)
	assert.Len(t, store.Profiles(), 1)
	assert.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, path, "confirm=true").StatusCode)
	assert.Empty(t, store.Profiles())
}

func TestReviewEditor_SharedByDetailAndReview(t *testing.T) {
	dir := t.TempDir()
	ids := plantRecordings(t, dir, 1)
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	snap, err := store.Snapshot(ids[0])
	require.NoError(t, err)
	for _, path := range []string{recordingsPath + "/" + ids[0], recordingsPath + "/review?id=" + ids[0]} {
		resp := h.get(path)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		page := string(readBody(t, resp))
		assert.Contains(t, page, `name="revision" value="`+snap.Revision+`"`)
		assert.Contains(t, page, `name="action" value="accept"`)
		assert.Contains(t, page, "Correct transcript")
	}
}

func TestReviewEdit_RequiresRevisionAndAcceptsExplicitVerdict(t *testing.T) {
	dir := t.TempDir()
	ids := plantRecordings(t, dir, 1)
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	before, err := store.Snapshot(ids[0])
	require.NoError(t, err)
	path := recordingsPath + "/" + ids[0]
	assert.Equal(t, http.StatusConflict, postRecordingForm(t, h, path, "action=accept").StatusCode)
	assert.Equal(t, http.StatusSeeOther, postRecordingForm(t, h, path, "action=accept&revision="+url.QueryEscape(before.Revision)).StatusCode)
	assert.Equal(t, http.StatusConflict, postRecordingForm(t, h, path, "action=accept&revision="+url.QueryEscape(before.Revision)).StatusCode)
}
