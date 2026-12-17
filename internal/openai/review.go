package openai

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"

	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

//go:embed reviewassets/*
var reviewAssets embed.FS

func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, fmt.Errorf("invalid query: %w", err))
		return
	}
	ids, selected := query[recordingIDKey]
	if selected && (len(ids) != 1 || !recordings.ValidID(ids[0])) {
		s.writeError(w, http.StatusBadRequest, errors.New("id must be one recording id"))
		return
	}
	id := ""
	if selected {
		id = ids[0]
	}
	if !selected {
		list, _, listErr := s.recordings.List("", 1)
		if listErr != nil {
			s.log.Error("could not list recordings", slog.String("request_id", record(r).id), slog.Any("error", listErr))
			s.writeError(w, http.StatusInternalServerError, errors.New("could not list recordings"))
			return
		}
		if len(list) == 0 {
			s.serveReview(w, r, nil, nil)
			return
		}
		id = list[0].ID
	}
	older, newer, err := s.recordings.Neighbours(id)
	if err != nil {
		s.serveReview(w, r, nil, err)
		return
	}
	snap, readErr := s.recordings.Snapshot(id)
	s.renderReview(w, r, &snap.Recording, readErr, older, newer)
}

// serveReview writes the response to a full recording read.
func (s *Server) serveReview(w http.ResponseWriter, r *http.Request, rec *recordings.Recording, readErr error) {
	s.renderReview(w, r, rec, readErr, "", "")
}

func (s *Server) renderReview(w http.ResponseWriter, r *http.Request, rec *recordings.Recording, readErr error, older, newer string) {
	var row *recordingRow
	unavailable := errors.Is(readErr, recordings.ErrNotFound)
	if readErr != nil && !unavailable {
		s.recordingFailure(w, r, readErr)
		return
	}
	if rec != nil && readErr == nil {
		value := newRecordingRow(rec)
		value.Profiles = profileChoices(s.recordings.Profiles(), rec.Profiles)
		row = &value
	}
	var rendered bytes.Buffer
	if err := reviewHome(row, unavailable, older, newer).Render(r.Context(), &rendered); err != nil {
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
	if name != "review.css" && name != "theme.js" && name != "navigation.js" && name != "editor.js" && name != "htmx.min.js" {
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
