package openai

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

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
