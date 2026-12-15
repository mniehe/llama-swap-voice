package recordings

import "errors"

// ErrConflict marks a conditional edit whose revision is missing or stale.
var ErrConflict = errors.New("recording revision conflict")

// Snapshot is the full recording at an opaque, recording-bound revision.
type Snapshot struct {
	Recording Recording
	Revision  string
}

// retentionRepository is the domain's narrow boundary to persistence. Each
// method is atomic with respect to the store's saves, edits and collection.
type retentionRepository interface {
	snapshot(id string) (Snapshot, error)
	setKeepIfRevision(id, revision string, keep bool) error
}

type retentionDomain struct{ repository retentionRepository }

func (d retentionDomain) snapshot(id string) (Snapshot, error) {
	return d.repository.snapshot(id)
}

func (d retentionDomain) setKeep(id, revision string, keep bool) error {
	if revision == "" {
		return ErrConflict
	}
	return d.repository.setKeepIfRevision(id, revision, keep)
}

// Snapshot reads a full recording and its current revision together.
func (s *Store) Snapshot(id string) (Snapshot, error) {
	return (retentionDomain{repository: jsonRetention{store: s}}).snapshot(id)
}

// SetKeepIfRevision changes retention only if revision names the current
// persisted state. Unlike the unversioned facade, it may release a corrected
// recording without clearing its correction.
func (s *Store) SetKeepIfRevision(id, revision string, keep bool) error {
	return (retentionDomain{repository: jsonRetention{store: s}}).setKeep(id, revision, keep)
}
