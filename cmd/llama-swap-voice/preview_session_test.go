//go:build preview

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	seed "github.com/mniehe/llama-swap-voice/internal/preview"
)

func TestSessionRejectsUnownedPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "capability"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "archive")
	if err := os.Mkdir(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(archive, "probe-123.tmp")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openSession(root, "wrong"); err == nil {
		t.Error("accepted unowned directory")
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "untouched" {
		t.Fatalf("sentinel %q, error %v", data, err)
	}
}

func TestSessionRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "capability"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "archive")); err != nil {
		t.Fatal(err)
	}
	if _, err := openSession(root, "secret"); err == nil {
		t.Fatal("accepted a symlinked archive")
	}
}

func TestSessionReusesEditsAndFreshSession(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "capability"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := seed.Create(filepath.Join(root, "archive"), time.Now(), 42)
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := store.List("", 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list = %v, error %v", rows, err)
	}
	snap, err := store.Snapshot(rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetKeepIfRevision(rows[0].ID, snap.Revision, true); err != nil {
		t.Fatal(err)
	}
	reopened, err := openSession(root, "secret")
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Snapshot(rows[0].ID)
	if err != nil || !got.Recording.Keep {
		t.Fatalf("saved edit: keep %v, error %v", got.Recording.Keep, err)
	}
	fresh := t.TempDir()
	if _, err = openSession(fresh, "secret"); err == nil {
		t.Fatal("accepted a fresh session without capability")
	}
}
