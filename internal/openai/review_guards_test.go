package openai

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewRequestIdentifierBound(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	path := recordingsPath + "/" + id + "/keep"
	for _, length := range []int{maxReviewRequestBytes + 1, maxReviewRequestBytes} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+path, strings.NewReader("keep=true&revision="+reviewToken(t, store, id)))
		require.NoError(t, err)
		req.Header.Set("Content-Type", formType)
		req.Header.Set("X-Review-Response", "json")
		req.Header.Set("X-Review-Request", strings.Repeat("a", length))
		resp, err := h.server.Client().Do(req)
		require.NoError(t, err)
		closeQuietly(t, resp.Body)
		if length > maxReviewRequestBytes {
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		} else {
			assert.Equal(t, http.StatusOK, resp.StatusCode)
		}
	}
}

func TestReviewEnhancedGuards(t *testing.T) {
	dir := t.TempDir()
	id := plantRecordings(t, dir, 1)[0]
	h, store := newRecordingHarnessIn(t, dir, recordedText)
	token := reviewToken(t, store, id)
	target := recordingsPath + "/" + id + "/keep"
	for _, tc := range []struct {
		name, path, body, host, origin string
		status                         int
	}{
		{name: "origin", path: target, body: "keep=true&revision=" + token, origin: "https://other.example", status: http.StatusForbidden},
		{name: "host", path: target, body: "keep=true&revision=" + token, host: "other.example", status: http.StatusForbidden},
		{name: "bound", path: target, body: "keep=true&revision=" + token + "&pad=" + strings.Repeat("x", maxKeepFormBytes), status: http.StatusBadRequest},
		{name: "missing", path: recordingsPath + "/20261125T153000Z-ffffffff/keep", body: "keep=true&revision=" + token, status: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.server.URL+tc.path, strings.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", formType)
			req.Header.Set("X-Review-Response", "json")
			if tc.host != "" {
				req.Host = tc.host
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, err := h.server.Client().Do(req)
			require.NoError(t, err)
			defer closeQuietly(t, resp.Body)
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
			assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
		})
	}
	assert.Equal(t, token, reviewToken(t, store, id))
}
