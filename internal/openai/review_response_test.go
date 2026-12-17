package openai

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewEditorIncludesAutosave(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, _ := newRecordingHarnessIn(t, dir, recordedText)
	for _, path := range []string{recordingsPath + "/" + id, recordingsPath + "/review?id=" + id} {
		resp := h.get(path)
		body := string(readBody(t, resp))
		assert.Contains(t, body, "/recordings/assets/editor.js")
		assert.Contains(t, body, `data-autosave`)
	}
}

func TestReviewEnhancedResponses(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	path := recordingsPath + "/" + id
	post := func(path, body string, enhanced bool) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", formType)
		if enhanced {
			req.Header.Set("X-Review-Response", "json")
			req.Header.Set("X-Review-Request", "synthetic-request")
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { closeQuietly(t, resp.Body) })
		return resp
	}
	token := reviewToken(t, store, id)
	resp := post(path, "action=correct&correctText=synthetic&revision="+token, true)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Equal(t, framePolicy, resp.Header.Get("Content-Security-Policy"))
	var result struct {
		ID                string `json:"id"`
		Revision          string `json:"revision"`
		HTML              string `json:"html"`
		SubmittedRevision string `json:"submittedRevision"`
		RequestID         string `json:"requestId"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
	assert.Equal(t, id, result.ID)
	assert.Equal(t, token, result.SubmittedRevision)
	assert.Equal(t, "synthetic-request", result.RequestID)
	assert.NotEqual(t, token, result.Revision)
	assert.Equal(t, reviewToken(t, store, id), result.Revision)
	assert.Contains(t, result.HTML, `value="`+result.Revision+`"`)
	assert.Contains(t, result.HTML, "synthetic")
	stale := post(path, "action=accept&revision="+token, true)
	assert.Equal(t, http.StatusConflict, stale.StatusCode)
	resp = post(path+"/keep", "keep=false&revision="+result.Revision, true)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&result))
	assert.Equal(t, id, result.ID)
	assert.Equal(t, reviewToken(t, store, id), result.Revision)
	fallback := post(path+"/keep", "keep=true&revision="+result.Revision, false)
	assert.Equal(t, http.StatusSeeOther, fallback.StatusCode)
}
