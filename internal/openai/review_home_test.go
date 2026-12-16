package openai

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"

	"github.com/mniehe/llama-swap-voice/internal/recordings"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewHome_RejectsAmbiguousSelection(t *testing.T) {
	h, store, _ := newRecordingHarness(t, recordedText)
	require.Equal(t, http.StatusOK, h.transcribe(nil, []byte(streamedWAV)).StatusCode)
	id := onlyRecording(t, store).ID
	for _, query := range []string{"?id=", "?id=invalid", "?id=" + id + "&id=" + id, "?id=" + id + "%ZZ"} {
		resp := h.get("/recordings/review" + query)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s", query)
	}
}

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
	assert.Contains(t, page, `href="/recordings/review?id=`+older.ID+`"`)
	assert.NotContains(t, page, "autoplay")
	assert.Equal(t, "frame-ancestors 'none'", resp.Header.Get("Content-Security-Policy"))
}

func TestReviewRoutes_Disabled_NotFound(t *testing.T) {
	h := newHarness(t, serveTranscript(t, recordedText))
	for _, path := range []string{"/recordings/review", "/recordings/assets/review.css", "/recordings/assets/theme.js", "/recordings/assets/navigation.js", "/recordings/assets/htmx.min.js"} {
		resp := h.get(path)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "%s", path)
	}
}

func TestReviewAssets_ProtectedAndEmbedded(t *testing.T) {
	h, _, _ := newRecordingHarness(t, recordedText)
	for _, path := range []string{"/recordings/review", "/recordings/assets/review.css", "/recordings/assets/theme.js", "/recordings/assets/navigation.js", "/recordings/assets/htmx.min.js"} {
		denied := h.requestAs(http.MethodGet, path, "evil.example", "", nil)
		assert.Equal(t, http.StatusForbidden, denied.StatusCode, "%s", path)
		assert.Equal(t, "no-store", denied.Header.Get("Cache-Control"), "%s", path)
		allowed := h.get(path)
		assert.Equal(t, http.StatusOK, allowed.StatusCode, "%s", path)
		assert.Equal(t, "no-store", allowed.Header.Get("Cache-Control"), "%s", path)
		assert.Equal(t, "frame-ancestors 'none'", allowed.Header.Get("Content-Security-Policy"), "%s", path)
	}
}

func TestReviewRead_WrappedNotFound_ShowsUnavailable(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{log: slog.New(slog.NewTextHandler(&logs, nil))}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/recordings/review", http.NoBody)
	s.serveReview(w, req, nil, fmt.Errorf("read: %w", recordings.ErrNotFound))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Recording unavailable")
	assert.Contains(t, w.Body.String(), `href="/recordings"`)
	assert.NotContains(t, w.Body.String(), "No recordings yet")
	assert.NotContains(t, logs.String(), "recording request failed")
}

func TestReviewRead_StorageFailure_LoggedGenericError(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{log: slog.New(slog.NewTextHandler(&logs, nil))}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/recordings/review", http.NoBody)
	s.serveReview(w, req, nil, errors.New("private disk failure"))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, contentTypeJSON, w.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"error":{"message":"could not read the recording"}}`, w.Body.String())
	assert.NotContains(t, w.Body.String(), "private disk failure")
	assert.Contains(t, logs.String(), "recording request failed")
	assert.Contains(t, logs.String(), "private disk failure")
}

func TestReviewHome_Selection_NavigatesCurrentOrder(t *testing.T) {
	h, store, _ := newRecordingHarness(t, recordedText)
	for i := range 3 {
		require.Equal(t, http.StatusOK, h.transcribe(nil, []byte(streamedWAV)).StatusCode)
		waitForRecordings(t, store, i+1)
	}
	rows := waitForRecordings(t, store, 3)
	newest, middle, oldest := rows[0].ID, rows[1].ID, rows[2].ID
	resp := h.get("/recordings/review?id=" + middle)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	page := string(readBody(t, resp))
	assert.Contains(t, page, `src="/recordings/`+middle+`/audio"`)
	assert.Contains(t, page, `href="/recordings/review?id=`+oldest+`"`)
	assert.Contains(t, page, `href="/recordings/review?id=`+newest+`"`)
	invalid := h.get("/recordings/review?id=invalid")
	assert.Equal(t, http.StatusOK, invalid.StatusCode)
	assert.Contains(t, string(readBody(t, invalid)), "Recording unavailable")
	for _, id := range []string{"", "20261125T153200Z-deadbeef"} {
		stale := h.get("/recordings/review?id=" + id)
		assert.Equal(t, http.StatusOK, stale.StatusCode)
		body := string(readBody(t, stale))
		assert.Contains(t, body, "Recording unavailable")
		assert.Contains(t, body, `href="/recordings/review"`)
		assert.NotContains(t, body, "<audio")
	}
	oldestPage := string(readBody(t, h.get("/recordings/review?id="+oldest)))
	assert.NotContains(t, oldestPage, `data-direction="older"`)
	assert.Contains(t, oldestPage, `href="/recordings/review?id=`+middle+`"`)
	newestPage := string(readBody(t, h.get("/recordings/review?id="+newest)))
	assert.NotContains(t, newestPage, `data-direction="newer"`)
	assert.Contains(t, newestPage, `href="/recordings/review?id=`+middle+`"`)

}
