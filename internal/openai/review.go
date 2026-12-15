package openai

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"

	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

//go:embed reviewassets/*
var reviewAssets embed.FS

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	list, _, err := s.recordings.List("", 1)
	if err != nil {
		s.log.Error("could not list recordings", slog.String("request_id", record(r).id), slog.Any("error", err))
		s.writeError(w, http.StatusInternalServerError, errors.New("could not list recordings"))
		return
	}
	if len(list) == 0 {
		s.serveReview(w, r, nil, nil)
		return
	}
	rec, readErr := s.recordings.Recording(list[0].ID)
	s.serveReview(w, r, &rec, readErr)
}

// serveReview writes the response to a full recording read.
func (s *Server) serveReview(w http.ResponseWriter, r *http.Request, rec *recordings.Recording, readErr error) {
	var row *recordingRow
	unavailable := errors.Is(readErr, recordings.ErrNotFound)
	if readErr != nil && !unavailable {
		s.recordingFailure(w, r, readErr)
		return
	}
	if rec != nil && readErr == nil {
		value := newRecordingRow(rec)
		row = &value
	}
	var rendered bytes.Buffer
	if err := reviewHome(row, unavailable).Render(r.Context(), &rendered); err != nil {
		s.writeError(w, http.StatusInternalServerError, fmt.Errorf("could not render review: %w", err))
		return
	}
	w.Header().Set("Content-Type", contentTypeHTML)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", framePolicy)
	if _, err := rendered.WriteTo(w); err != nil {
		s.logWriteFailure(err)
	}
}

func (s *Server) handleReviewAsset(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.URL.Path)
	if name != "review.css" && name != "theme.js" && name != "htmx.min.js" {
		s.handleNotFound(w, r)
		return
	}
	data, err := reviewAssets.ReadFile(path.Join("reviewassets", name))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	if name == "review.css" {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	}
	w.Header().Set("Content-Security-Policy", framePolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(data); err != nil {
		s.logWriteFailure(err)
	}
}
