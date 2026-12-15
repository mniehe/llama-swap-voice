package openai

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewHome_ListMetadataFailure_LogsCause(t *testing.T) {
	h, store, dir := newRecordingHarness(t, recordedText)
	require.Equal(t, http.StatusOK, h.transcribe(nil, []byte(streamedWAV)).StatusCode)
	rec := onlyRecording(t, store)
	require.NoError(t, os.Remove(filepath.Join(dir, rec.ID+".json")))

	logs := &logBuffer{}
	h.service.log = slog.New(slog.NewJSONHandler(logs, nil))
	resp := h.get("/recordings/review")
	requireJSONError(t, resp, http.StatusInternalServerError)
	assert.Contains(t, logs.text(), "read recording metadata")
	assert.Contains(t, logs.text(), rec.ID)
}
