package openai

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewHome_Empty_ShowsNavigation(t *testing.T) {
	h, _, _ := newRecordingHarness(t, recordedText)
	resp := h.get("/recordings/review")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	page := string(readBody(t, resp))
	assert.Contains(t, page, "No recordings yet")
	assert.Contains(t, page, `href="/recordings"`)
	assert.Contains(t, page, `href="/recordings/profiles"`)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
}

func TestReviewHome_Newest_NativePlaybackAndEscaping(t *testing.T) {
	h, store, _ := newRecordingHarness(t, scriptTranscript)
	require.Equal(t, http.StatusOK, h.transcribe(nil, []byte(streamedWAV)).StatusCode)
	older := onlyRecording(t, store)
	require.Equal(t, http.StatusOK, h.transcribe(nil, []byte(streamedWAV)).StatusCode)
	newest := waitForRecordings(t, store, 2)[0]
	resp := h.get("/recordings/review")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	page := string(readBody(t, resp))
	assert.Contains(t, page, escapedTranscript)
	assert.Contains(t, page, `<audio controls preload="none" src="/recordings/`+newest.ID+`/audio">`)
	assert.NotContains(t, page, older.ID)
	assert.NotContains(t, page, "autoplay")
	assert.Equal(t, "frame-ancestors 'none'", resp.Header.Get("Content-Security-Policy"))
}

func TestReviewRoutes_Disabled_NotFound(t *testing.T) {
	h := newHarness(t, serveTranscript(t, recordedText))
	for _, path := range []string{"/recordings/review", "/recordings/assets/review.css", "/recordings/assets/theme.js", "/recordings/assets/htmx.min.js"} {
		resp := h.get(path)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "%s", path)
	}
}

func TestReviewAssets_ProtectedAndEmbedded(t *testing.T) {
	h, _, _ := newRecordingHarness(t, recordedText)
	for _, path := range []string{"/recordings/review", "/recordings/assets/review.css", "/recordings/assets/theme.js", "/recordings/assets/htmx.min.js"} {
		denied := h.requestAs(http.MethodGet, path, "evil.example", "", nil)
		assert.Equal(t, http.StatusForbidden, denied.StatusCode, "%s", path)
		assert.Equal(t, "no-store", denied.Header.Get("Cache-Control"), "%s", path)
		allowed := h.get(path)
		assert.Equal(t, http.StatusOK, allowed.StatusCode, "%s", path)
		assert.Equal(t, "no-store", allowed.Header.Get("Cache-Control"), "%s", path)
		assert.Equal(t, "frame-ancestors 'none'", allowed.Header.Get("Content-Security-Policy"), "%s", path)
	}
}
