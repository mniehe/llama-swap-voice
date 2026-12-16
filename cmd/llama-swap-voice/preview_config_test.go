//go:build preview

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreviewDoesNotReseedEmptyArchive(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "archive")
	if err := os.Mkdir(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "capability"), []byte("test-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seeded"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOICE_PREVIEW_ROOT", root)
	t.Setenv("VOICE_PREVIEW_CAPABILITY", "test-secret")
	handled, err := previewPrepare([]string{"seed"})
	if !handled || err == nil {
		t.Errorf("seeded session: handled=%v error=%v", handled, err)
	}
	entries, err := os.ReadDir(archive)
	if err != nil || len(entries) != 0 {
		t.Fatalf("archive entries=%d error=%v", len(entries), err)
	}
}

func TestPreviewRejectsUnseededOrSymlinkedVoices(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "capability"), []byte("test-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seeded"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "voices")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOICE_PREVIEW_ROOT", root)
	t.Setenv("VOICE_PREVIEW_CAPABILITY", "test-secret")
	_, _, err := previewDefaults()
	if err == nil {
		t.Fatal("accepted an unseeded session with symlinked voices")
	}
}

func TestPreviewDefaultsIgnoreInheritedServicePaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "capability"), []byte("test-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seeded"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "voices"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "voices", "preview.wav"), []byte("tone"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOICE_PREVIEW_ROOT", root)
	t.Setenv("VOICE_PREVIEW_CAPABILITY", "test-secret")
	t.Setenv("LLAMA_SWAP_VOICE_RECORDINGS_DIR", "/hostile/recordings")
	t.Setenv("LLAMA_SWAP_VOICE_VOICES_DIR", "/hostile/voices")
	t.Setenv("LLAMA_SWAP_VOICE_HOST", "0.0.0.0")
	cfg, enabled, err := previewDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if !enabled || cfg.Host != "127.0.0.1" || cfg.Port != 18080 || cfg.Recordings.Dir != filepath.Join(root, "archive") || cfg.Voices.Dir != filepath.Join(root, "voices") {
		t.Fatalf("preview defaults enabled=%v host=%q port=%d recordings=%q voices=%q", enabled, cfg.Host, cfg.Port, cfg.Recordings.Dir, cfg.Voices.Dir)
	}
}
