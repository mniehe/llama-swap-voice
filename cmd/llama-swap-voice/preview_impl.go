//go:build preview

package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	seed "github.com/mniehe/llama-swap-voice/internal/preview"
	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

const listenAddress = "127.0.0.1:18080"

var previewActive bool

func activatePreview() { previewActive = true }

func checkedSession(root, capability string) (string, error) {
	if root == "" || capability == "" || !filepath.IsAbs(root) {
		return "", errors.New("missing preview session capability")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != filepath.Clean(root) {
		return "", errors.New("preview session path is missing or contains symlinks")
	}
	for _, path := range []string{root, filepath.Join(root, "archive")} {
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			return "", errors.New("preview session directory is not private")
		}
	}
	marker := filepath.Join(root, "capability")
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 256 {
		return "", errors.New("invalid preview session marker")
	}
	value, err := os.ReadFile(marker)
	if err != nil || subtle.ConstantTimeCompare(value, []byte(capability)) != 1 {
		return "", errors.New("preview session capability does not match")
	}
	return filepath.Join(root, "archive"), nil
}

func openSession(root, capability string) (*recordings.Store, error) {
	dir, err := checkedSession(root, capability)
	if err != nil {
		return nil, err
	}
	store, err := recordings.Open(dir, time.Now, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return nil, fmt.Errorf("open preview archive: %w", err)
	}
	return store, nil
}

func chooseSeed(value string) (int64, error) {
	if value != "" {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid preview seed: %w", err)
		}
		return n, nil
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0, fmt.Errorf("generate seed: %w", err)
	}
	n, err := strconv.ParseInt(hex.EncodeToString(raw[:7]), 16, 64)
	if err != nil {
		return 0, fmt.Errorf("parse seed: %w", err)
	}
	return n, nil
}

func previewDefaults() (ServiceConfig, bool, error) {
	root := os.Getenv("VOICE_PREVIEW_ROOT")
	dir, err := checkedSession(root, os.Getenv("VOICE_PREVIEW_CAPABILITY"))
	if err != nil {
		return ServiceConfig{}, true, err
	}
	marker, err := os.Lstat(filepath.Join(root, "seeded"))
	if err != nil || !marker.Mode().IsRegular() || marker.Mode().Perm() != 0o600 {
		return ServiceConfig{}, true, errors.New("preview session is not seeded")
	}
	voiceDir := filepath.Join(root, "voices")
	info, err := os.Lstat(voiceDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return ServiceConfig{}, true, errors.New("preview voices directory is not private")
	}
	entries, err := os.ReadDir(voiceDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "preview.wav" || !entries[0].Type().IsRegular() {
		return ServiceConfig{}, true, errors.New("invalid preview voice")
	}
	cfg := defaultConfig
	cfg.Host, cfg.Port = "127.0.0.1", 18080
	cfg.Voices.Dir, cfg.Voices.Default = filepath.Join(root, "voices"), "preview"
	cfg.Recordings.Enable, cfg.Recordings.Dir = true, dir
	return cfg, true, nil
}

func previewPrepare(args []string) (bool, error) {
	if len(args) != 1 || (args[0] != "seed" && args[0] != "check") {
		return false, nil
	}
	root := os.Getenv("VOICE_PREVIEW_ROOT")
	dir, err := checkedSession(root, os.Getenv("VOICE_PREVIEW_CAPABILITY"))
	if err != nil {
		return true, err
	}
	if args[0] == "check" {
		return true, nil
	}
	if _, statErr := os.Lstat(filepath.Join(root, "seeded")); !errors.Is(statErr, os.ErrNotExist) {
		return true, errors.New("preview session already seeded or ambiguous")
	}
	marker, err := os.OpenFile(filepath.Join(root, "seeding"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return true, fmt.Errorf("claim preview seed: %w", err)
	}
	if err = marker.Close(); err != nil {
		return true, fmt.Errorf("close seed marker: %w", err)
	}
	seedValue, err := chooseSeed(os.Getenv("VOICE_PREVIEW_SEED"))
	if err != nil {
		return true, err
	}
	voiceDir := filepath.Join(root, "voices")
	if err = os.Mkdir(voiceDir, 0o700); err != nil {
		return true, fmt.Errorf("create preview voices: %w", err)
	}
	wav, err := seed.Tone(1000, 440)
	if err != nil {
		return true, err
	}
	if err = os.WriteFile(filepath.Join(voiceDir, "preview.wav"), wav, 0o600); err != nil {
		return true, fmt.Errorf("write preview voice: %w", err)
	}
	if _, err = seed.Create(dir, time.Now(), seedValue); err != nil {
		return true, fmt.Errorf("seed preview: %w", err)
	}
	if err = os.Rename(filepath.Join(root, "seeding"), filepath.Join(root, "seeded")); err != nil {
		return true, fmt.Errorf("publish preview seed: %w", err)
	}
	fmt.Printf("Preview seed: %d\n", seedValue)
	return true, nil
}

func previewBound(bindErr error) error {
	if !previewActive {
		return bindErr
	}
	root := os.Getenv("VOICE_PREVIEW_ROOT")
	if _, err := checkedSession(root, os.Getenv("VOICE_PREVIEW_CAPABILITY")); err != nil {
		return err
	}
	if bindErr != nil {
		if _, statErr := os.Lstat(filepath.Join(root, "ready")); errors.Is(statErr, os.ErrNotExist) {
			failedPath := filepath.Join(root, "failed.tmp")
			failed, createErr := os.OpenFile(failedPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if createErr != nil {
				return errors.Join(bindErr, fmt.Errorf("record startup failure: %w", createErr))
			}
			_, writeErr := failed.WriteString(bindErr.Error())
			if markerErr := errors.Join(writeErr, failed.Close()); markerErr != nil {
				return errors.Join(bindErr, fmt.Errorf("write startup failure: %w", markerErr))
			}
			if renameErr := os.Rename(failedPath, filepath.Join(root, "failed")); renameErr != nil {
				return errors.Join(bindErr, fmt.Errorf("publish startup failure: %w", renameErr))
			}
		}
		return bindErr
	}
	ready, err := os.OpenFile(filepath.Join(root, "ready"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if closeErr := ready.Close(); closeErr != nil {
			return fmt.Errorf("close readiness marker: %w", closeErr)
		}
	} else if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("write readiness marker: %w", err)
	}
	fmt.Printf("Review: http://%s/recordings/review\nLibrary: http://%s/recordings\n", listenAddress, listenAddress)
	return nil
}

func previewHTTPHandler(next http.Handler) (http.Handler, error) {
	if !previewActive {
		return next, nil
	}
	var version [16]byte
	if _, err := rand.Read(version[:]); err != nil {
		return nil, fmt.Errorf("generate reload version: %w", err)
	}
	return previewHandler(next, hex.EncodeToString(version[:])), nil
}

const reloadScript = `<script>(()=>{const v=%s;setInterval(async()=>{try{let r=await fetch('/__preview_version',{cache:'no-store'});if(r.ok&&await r.text()!==v)location.reload()}catch{}} ,1000)})();</script>`

type pageWriter struct {
	http.ResponseWriter
	html bool
}

func (w *pageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *pageWriter) Write(b []byte) (int, error) {
	w.html = strings.HasPrefix(w.Header().Get("Content-Type"), "text/html")
	return w.ResponseWriter.Write(b)
}
func previewHandler(next http.Handler, version string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__preview_version" {
			if r.Method != http.MethodGet || r.Host != listenAddress || (r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			if _, err := io.WriteString(w, version); err != nil {
				return
			}
			return
		}
		if r.URL.Path != "/recordings" && !strings.HasPrefix(r.URL.Path, "/recordings/") {
			http.NotFound(w, r)
			return
		}
		wrapped := &pageWriter{ResponseWriter: w}
		next.ServeHTTP(wrapped, r)
		if wrapped.html && r.Method == http.MethodGet {
			if _, err := fmt.Fprintf(w, reloadScript, strconv.Quote(version)); err != nil {
				return
			}
		}
	})
}
