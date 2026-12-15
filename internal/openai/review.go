package openai

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"net/http"
	"path"
)

//go:embed reviewassets/*
var reviewAssets embed.FS

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	list, _, err := s.recordings.List("", 1)
	if err != nil {
		s.writeError(w, http.StatusInternalServerError, errors.New("could not list recordings"))
		return
	}
	var row *recordingRow
	unavailable := false
	if len(list) != 0 {
		rec, readErr := s.recordings.Recording(list[0].ID)
		if readErr != nil {
			unavailable = true
		} else {
			value := newRecordingRow(&rec)
			row = &value
		}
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
