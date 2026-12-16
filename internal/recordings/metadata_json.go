package recordings

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// metadataVersion is the format every write produces. Version 1 lacks the
// validation field; version 0, the legacy format, also lacks the revision.
const (
	metadataVersion = 2
	firstRevisioned = 1
	generationBytes = 32
)

// revisionedFields are the fields a version 1 file must hold, and
// validatedFields what version 2 adds to them.
var (
	revisionedFields = []string{"at", "durationMs", "source", "transcript", "keep", "transcriptionError", "correctText", "profiles"}
	validatedFields  = []string{"validation"}
)

// jsonRetention implements the domain's conditional operations using the
// same lock, bounded JSON reads and atomic replacement as the Store facade.
type jsonRetention struct{ store *Store }

func (j jsonRetention) snapshot(id string) (Snapshot, error) {
	if !ValidID(id) {
		return Snapshot{}, ErrNotFound
	}
	s := j.store
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, meta, err := s.indexedMetadata(id)
	if err != nil {
		return Snapshot{}, err
	}
	got := s.recordingOf(rec, &meta)
	got.Transcript = meta.Transcript
	got.CorrectText = meta.CorrectText
	return Snapshot{Recording: got, Revision: meta.revision}, nil
}

// updateIfRevision applies change to the recording id if revision names its
// current state, and returns the state it wrote. Validation, the change and
// the write happen under one hold of the lock, so a refused change writes
// nothing and no other edit, save or collection runs in between.
func (j jsonRetention) updateIfRevision(id, revision string, change reviewChange) (Snapshot, error) {
	if !ValidID(id) {
		return Snapshot{}, ErrNotFound
	}
	s := j.store
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, meta, err := s.indexedMetadata(id)
	if err != nil {
		return Snapshot{}, err
	}
	if revision != meta.revision {
		return Snapshot{}, ErrConflict
	}
	live := func(profile string) bool { return s.profileIndex(profile) >= 0 }
	next, err := change(meta.review(), live)
	if err != nil {
		return Snapshot{}, err
	}
	meta.setReview(next)
	if err := s.rewrite(rec, &meta); err != nil {
		return Snapshot{}, err
	}
	got := s.recordingOf(rec, &meta)
	got.Transcript = meta.Transcript
	got.CorrectText = meta.CorrectText
	return Snapshot{Recording: got, Revision: meta.revision}, nil
}

// review is the reviewable part of meta.
func (meta *metadata) review() review {
	return review{
		transcript:  meta.Transcript,
		validation:  meta.Validation,
		correctText: meta.CorrectText,
		keep:        meta.Keep,
		speakers:    slices.Clone(meta.Profiles),
	}
}

// setReview stores r in meta. The transcript is never written back.
func (meta *metadata) setReview(r review) {
	meta.Validation = r.validation
	meta.TranscriptionError = r.validation == Corrected
	meta.CorrectText = r.correctText
	meta.Keep = r.keep
	meta.Profiles = r.speakers
}

func newGeneration(meta *metadata) error {
	var raw [generationBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("pick metadata revision: %w", err)
	}
	meta.Version = metadataVersion
	meta.Generation = hex.EncodeToString(raw[:])
	return nil
}

// decodeVersion refuses partial or unsupported current-format markers; they
// must never fall back to the legacy protection rules.
func decodeVersion(versionJSON, generationJSON json.RawMessage, data []byte) (version int, generation string, err error) {
	if versionJSON == nil && generationJSON == nil {
		return 0, "", nil
	}
	if len(versionJSON) == 0 || string(versionJSON) == "null" || json.Unmarshal(versionJSON, &version) != nil ||
		version < firstRevisioned || version > metadataVersion ||
		len(generationJSON) == 0 || json.Unmarshal(generationJSON, &generation) != nil || !validGeneration(generation) {
		return 0, "", errors.New("unsupported or malformed metadata format")
	}
	// All fields written by this version are required, even when their value
	// is the zero value. This prevents a damaged current file from being edited.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return 0, "", err
	}
	required := revisionedFields
	if version == metadataVersion {
		required = slices.Concat(revisionedFields, validatedFields)
	}
	for _, name := range required {
		field, ok := fields[name]
		if !ok || string(field) == "null" {
			return 0, "", fmt.Errorf("missing current metadata field %s", name)
		}
	}
	return version, generation, nil
}

// storedValidation returns the validation of a file. Only version 2 stores
// one, and it must agree with the transcription error flag and the correct
// text. An older file has a validation only by its flag: a flagged file was
// corrected, and any other is unverified.
func storedValidation(version int, stored *storedMetadata) (Validation, error) {
	if version < metadataVersion {
		if stored.Validation != nil {
			return Unverified, fmt.Errorf("a version %d file holds a validation", version)
		}
		if stored.TranscriptionError {
			return Corrected, nil
		}
		return Unverified, nil
	}
	// decodeVersion matches keys exactly but the struct decode does not, so a
	// later case-variant null can still leave the field unset here.
	if stored.Validation == nil {
		return Unverified, errors.New("a current file has no validation")
	}
	validation := *stored.Validation
	if stored.TranscriptionError != (validation == Corrected) {
		return Unverified, errors.New("the transcription error flag disagrees with the validation")
	}
	if validation != Corrected && stored.CorrectText != "" {
		return Unverified, errors.New("an uncorrected recording holds a correct text")
	}
	return validation, nil
}

func validGeneration(value string) bool {
	if len(value) != generationBytes*2 {
		return false
	}
	raw, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(raw) == value
}

// A legacy file's token is derived from its exact bytes without migrating it.
// Every successful write changes to a fresh, persisted random generation, so
// old tokens cannot recur when visible values return to an earlier state.
func metadataRevision(id string, version int, generation string, data []byte) string {
	prefix := []byte(fmt.Sprintf("%d:%s:", version, id))
	if version == 0 {
		legacyDigest := sha256.Sum256(data)
		prefix = append(prefix, legacyDigest[:]...)
	} else {
		prefix = append(prefix, generation...)
	}
	sum := sha256.Sum256(prefix)
	return hex.EncodeToString(sum[:])
}
