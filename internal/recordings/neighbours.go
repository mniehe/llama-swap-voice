package recordings

import "slices"

// Neighbours returns adjacent IDs in capture order from the current index.
func (s *Store) Neighbours(id string) (older, newer string, err error) {
	if !ValidID(id) {
		return "", "", ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[id]
	if !ok {
		return "", "", ErrNotFound
	}
	pos, found := slices.BinarySearchFunc(s.order, rec, compareIndexed)
	if !found {
		return "", "", ErrNotFound
	}
	if pos > 0 {
		older = s.order[pos-1].id
	}
	if pos+1 < len(s.order) {
		newer = s.order[pos+1].id
	}
	return older, newer, nil
}
