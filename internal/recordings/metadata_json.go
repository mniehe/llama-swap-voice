package recordings

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const metadataVersion = 1
const generationBytes = 32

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

func (j jsonRetention) setKeepIfRevision(id, revision string, keep bool) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	s := j.store
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, meta, err := s.indexedMetadata(id)
	if err != nil {
		return err
	}
	if revision != meta.revision {
		return ErrConflict
	}
	meta.Keep = keep
	return s.rewrite(rec, &meta)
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
	if len(versionJSON) == 0 || string(versionJSON) == "null" || json.Unmarshal(versionJSON, &version) != nil || version != metadataVersion ||
		len(generationJSON) == 0 || json.Unmarshal(generationJSON, &generation) != nil || !validGeneration(generation) {
		return 0, "", errors.New("unsupported or malformed metadata format")
	}
	// All fields written by this version are required, even when their value
	// is the zero value. This prevents a damaged current file from being edited.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return 0, "", err
	}
	for _, name := range []string{"at", "durationMs", "source", "transcript", "keep", "transcriptionError", "correctText", "profiles"} {
		field, ok := fields[name]
		if !ok || string(field) == "null" {
			return 0, "", fmt.Errorf("missing current metadata field %s", name)
		}
	}
	return version, generation, nil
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
