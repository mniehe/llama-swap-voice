package recordings

import (
	"errors"
	"sync/atomic"
)

// ErrConflict marks a conditional edit whose revision is missing or stale.
var ErrConflict = errors.New("recording revision conflict")

// Snapshot is the full recording at an opaque, recording-bound revision.
type Snapshot struct {
	Recording Recording
	Revision  string
}

// reviewChange computes the next review from the current one and the
// profiles that exist now, or refuses with an error and no change.
type reviewChange func(current review, live liveProfile) (review, error)

// reviewRepository is the domain's narrow boundary to persistence. Each
// method is atomic with respect to the store's saves, edits, profile changes
// and collection.
type reviewRepository interface {
	snapshot(id string) (Snapshot, error)
	updateIfRevision(id, revision string, change reviewChange) (Snapshot, error)
}

type reviewDomain struct{ repository reviewRepository }

// keepCommitObserver is nil in production. Tests use it to observe the point
// after the repository releases its lock, without replacing the repository.
var keepCommitObserver atomic.Pointer[func(string)]

func (d reviewDomain) snapshot(id string) (Snapshot, error) {
	return d.repository.snapshot(id)
}

// setKeep changes retention alone: a release keeps every annotation and the
// original age, so the recording expires when it would have unannotated.
func (d reviewDomain) setKeep(id, revision string, keep bool) (Snapshot, error) {
	if revision == "" {
		return Snapshot{}, ErrConflict
	}
	result, err := d.repository.updateIfRevision(id, revision, func(current review, _ liveProfile) (review, error) {
		current.keep = keep
		return current, nil
	})
	if err == nil {
		if observer := keepCommitObserver.Load(); observer != nil {
			(*observer)(id)
		}
	}
	return result, err
}

func (d reviewDomain) annotate(id, revision string, edit *Edit) (Snapshot, error) {
	if !ValidID(id) {
		return Snapshot{}, ErrNotFound
	}
	if err := edit.check(); err != nil {
		return Snapshot{}, err
	}
	if revision == "" {
		return Snapshot{}, ErrConflict
	}
	return d.repository.updateIfRevision(id, revision, edit.apply)
}

func (s *Store) reviews() reviewDomain {
	return reviewDomain{repository: jsonRetention{store: s}}
}

// Snapshot reads a full recording and its current revision together.
func (s *Store) Snapshot(id string) (Snapshot, error) {
	return s.reviews().snapshot(id)
}

// AnnotateIfRevision applies edit to the recording id only if revision names
// its current state, and returns the state it wrote. Every accepted edit
// keeps the recording and leaves its time, audio and transcript alone.
//
// An edit without an instruction, with correct text outside Correct, an
// empty or out-of-bounds correction, a malformed, unknown or deleted speaker
// id, a speaker on an unverified or non-speech recording, or ClearNonSpeech
// on speech is ErrInvalid. A verdict that makes a recording with speakers
// non-speech is ErrUnconfirmed unless edit confirms that they go. A missing
// or stale revision is ErrConflict, and growth past the cap is ErrFull. Each
// refusal changes nothing.
func (s *Store) AnnotateIfRevision(id, revision string, edit *Edit) (Snapshot, error) {
	return s.reviews().annotate(id, revision, edit)
}

// SetKeepIfRevision changes retention only if revision names the current
// persisted state. Unlike the unversioned facade, it may release a corrected
// recording without clearing its correction.
func (s *Store) SetKeepIfRevision(id, revision string, keep bool) error {
	_, err := s.SetKeepSnapshotIfRevision(id, revision, keep)
	return err
}

// SetKeepSnapshotIfRevision changes retention and returns the exact state
// committed under the revision check, even if another edit follows it.
func (s *Store) SetKeepSnapshotIfRevision(id, revision string, keep bool) (Snapshot, error) {
	return s.reviews().setKeep(id, revision, keep)
}
