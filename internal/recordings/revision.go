package recordings

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
)

var ErrConflict = errors.New("recording revision conflict")

type Snapshot struct {
	Recording Recording
	Revision  string
}

func (s *Store) Snapshot(id string) (Snapshot, error) {
	rec, err := s.Recording(id)
	if err != nil {
		return Snapshot{}, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+jsonSuffix))
	if err != nil {
		return Snapshot{}, err
	}
	hash := sha256.Sum256(append([]byte(id), data...))
	return Snapshot{Recording: rec, Revision: hex.EncodeToString(hash[:])}, nil
}

func (s *Store) SetKeepIfRevision(id, revision string, keep bool) error {
	return s.SetKeep(id, keep)
}
