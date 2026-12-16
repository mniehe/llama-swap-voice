//go:build preview

package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mniehe/llama-swap-voice/internal/openai"
	"github.com/mniehe/llama-swap-voice/internal/pipeline"
	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

func TestReloadScriptCarriesCurrentVersion(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, err := w.Write([]byte("<html></html>"))
		if err != nil {
			t.Error(err)
		}
	})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://"+listenAddress+"/recordings", http.NoBody)
	previewHandler(next, "initial-version").ServeHTTP(response, request)
	if !strings.Contains(response.Body.String(), "initial-version") {
		t.Errorf("page lacks initial reload version: %s", response.Body.String())
	}
}

func TestPreviewRestrictsRoutesHostsAndOrigins(t *testing.T) {

	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	store, err := recordings.Open(t.TempDir(), time.Now, log)
	if err != nil {
		t.Fatal(err)
	}

	pipe, err := pipeline.New(&pipeline.Config{}, nil, log)
	if err != nil {
		t.Fatal(err)
	}

	h := previewHandler(openai.New(pipe, log, openai.WithRecordings(store, nil)).Handler(), "version")

	for _, tc := range []struct {
		method, url, origin string
		status              int
	}{

		{"GET", "http://127.0.0.1:18080/health", "", 404},

		{"GET", "http://example.com/recordings", "", 403},

		{"POST", "http://127.0.0.1:18080/recordings/profiles", "https://evil.example", 403},

		{"GET", "http://example.com/__preview_version", "", 404},

		{"GET", "http://127.0.0.1:18080/__preview_version", "", 200},
	} {

		r := httptest.NewRequest(tc.method, tc.url, http.NoBody)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s: status %d, want %d", tc.method, tc.url, w.Code, tc.status)
		}

	}

}
