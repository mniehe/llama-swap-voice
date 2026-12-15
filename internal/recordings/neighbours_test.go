package recordings

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNeighbours_OrderAndChanges(t *testing.T) {
	s, _ := openStore(t, t.TempDir())
	a := &indexed{id: "20261125T153000Z-00000002", at: start.Add(100 * time.Millisecond)}
	b := &indexed{id: "20261125T153000Z-00000001", at: start.Add(200 * time.Millisecond)}
	c := &indexed{id: "20261125T153000Z-00000003", at: start.Add(200 * time.Millisecond)}
	s.insert(c)
	s.insert(a)
	s.insert(b)
	check := func(id, older, newer string) {
		t.Helper()
		o, n, err := s.Neighbours(id)
		require.NoError(t, err)
		assert.Equal(t, older, o)
		assert.Equal(t, newer, n)
	}
	check(a.id, "", b.id)
	check(b.id, a.id, c.id)
	check(c.id, b.id, "")
	s.forget(b.id)
	check(a.id, "", c.id)
	check(c.id, a.id, "")
	_, _, err := s.Neighbours(b.id)
	require.ErrorIs(t, err, ErrNotFound)
	s.forget(c.id)
	check(a.id, "", "")
	s.insert(b)
	check(a.id, "", b.id)
	_, _, err = s.Neighbours("invalid")
	require.ErrorIs(t, err, ErrNotFound)
}
