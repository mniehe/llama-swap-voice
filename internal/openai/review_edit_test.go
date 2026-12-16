package openai

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
