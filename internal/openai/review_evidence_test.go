package openai

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mniehe/llama-swap-voice/internal/recordings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewEvidence_QuickKeepAndCorrectionEditor(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	before, err := store.Snapshot(id)
	require.NoError(t, err)
	page := fetchRecordingPage(t, h, id)
	assert.Contains(t, page, "<textarea name=\"correctText\" rows=\"4\">\n"+before.Recording.Transcript+"</textarea>")
	resp := postRecordingForm(t, h, recordingsPath+"/"+id+"/keep", "keep=true&revision="+before.Revision)
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	kept, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.True(t, kept.Recording.Keep)
	assert.Equal(t, recordings.Unverified, kept.Recording.Validation)
	for _, path := range []string{recordingsPath, recordingsPath + "/" + id} {
		body := string(readBody(t, h.get(path)))
		assert.Contains(t, body, "storage pressure")
		assert.Contains(t, body, "after capture")
		assert.Contains(t, body, "Confirm release")
	}
	resp = postRecordingForm(t, h, recordingsPath+"/"+id, "action=correct&correctText=corrected+words&revision="+kept.Revision)
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	page = fetchRecordingPage(t, h, id)
	assert.Contains(t, page, "<textarea name=\"correctText\" rows=\"4\">\ncorrected words</textarea>")
	assert.Contains(t, page, "Original transcript")
	assert.Less(t, strings.Index(page, "corrected words"), strings.Index(page, before.Recording.Transcript))
}

func TestReviewEvidence_NonSpeechCancellationKeepsOriginalRevision(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	person := addProfile(t, store, "Anna")
	path := recordingsPath + "/" + id
	resp := postRecordingForm(t, h, path, "action=add-speaker&verdict=accept&profile="+person.ID+"&revision="+reviewToken(t, store, id))
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	before, err := store.Snapshot(id)
	require.NoError(t, err)
	page := fetchRecordingPage(t, h, id)
	assert.Contains(t, page, "removes assigned speakers: Anna")
	assert.Contains(t, page, `name="revision" value="`+before.Revision+`"`)
	assert.Contains(t, page, `<a href="`+path+`">Cancel</a>`)
	cancel := h.get(path)
	assert.Equal(t, http.StatusOK, cancel.StatusCode)
	after, err := store.Snapshot(id)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}
