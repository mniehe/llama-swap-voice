package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mniehe/llama-swap-voice/cmd/voice-preview/seed"
	"github.com/mniehe/llama-swap-voice/internal/openai"
	"github.com/mniehe/llama-swap-voice/internal/pipeline"
	"github.com/mniehe/llama-swap-voice/internal/recordings"
)

const listenAddress = "127.0.0.1:18080"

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

func run() error {
	root, capability := os.Getenv("VOICE_PREVIEW_ROOT"), os.Getenv("VOICE_PREVIEW_CAPABILITY")
	dir, err := checkedSession(root, capability)
	if err != nil {
		return err
	}
	if len(os.Args) == 2 && os.Args[1] == "check" {
		return nil
	}
	if len(os.Args) == 2 && os.Args[1] == "seed" {
		seedValue, seedErr := chooseSeed(os.Getenv("VOICE_PREVIEW_SEED"))
		if seedErr != nil {
			return seedErr
		}
		if _, err = seed.Create(dir, time.Now(), seedValue); err != nil {
			return fmt.Errorf("seed preview: %w", err)
		}
		fmt.Printf("Preview seed: %d\n", seedValue)
		return nil
	}
	store, err := openSession(root, capability)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	pipe, err := pipeline.New(&pipeline.Config{}, nil, log)
	if err != nil {
		return fmt.Errorf("create preview pipeline: %w", err)
	}
	var version [16]byte
	if _, err = rand.Read(version[:]); err != nil {
		return fmt.Errorf("generate reload version: %w", err)
	}
	handler := previewHandler(openai.New(pipe, log, openai.WithRecordings(store, nil)).Handler(), hex.EncodeToString(version[:]))
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		listenErr := fmt.Errorf("listen on loopback: %w", err)
		if _, statErr := os.Lstat(filepath.Join(root, "ready")); errors.Is(statErr, os.ErrNotExist) {
			failedPath := filepath.Join(root, "failed.tmp")
			failed, createErr := os.OpenFile(failedPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if createErr != nil {
				return errors.Join(listenErr, fmt.Errorf("record startup failure: %w", createErr))
			}
			_, writeErr := failed.WriteString(listenErr.Error())
			if markerErr := errors.Join(writeErr, failed.Close()); markerErr != nil {
				return errors.Join(listenErr, fmt.Errorf("write startup failure: %w", markerErr))
			}
			if renameErr := os.Rename(failedPath, filepath.Join(root, "failed")); renameErr != nil {
				return errors.Join(listenErr, fmt.Errorf("publish startup failure: %w", renameErr))
			}
		}
		return listenErr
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
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	if err = server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve preview: %w", err)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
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
