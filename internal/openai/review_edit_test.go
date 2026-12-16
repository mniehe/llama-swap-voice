package openai

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
