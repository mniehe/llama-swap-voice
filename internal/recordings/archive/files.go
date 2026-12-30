package archive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/mniehe/llama-swap-voice/internal/database"
)

const (
	databaseName = "recordings.sqlite"
	audioName    = "audio"
	audioSuffix  = ".opus"
	stagedSuffix = ".tmp"

	dirMode  = 0o700
	fileMode = 0o600
	// othersAccess is every permission of the group and of other users.
	othersAccess = 0o077
)

// home is the archive's directory, locked against every other archive.
type home struct {
	path string
	root *os.Root
	// dir is the directory itself. It carries the lock, which ends when dir is
	// closed or the process dies.
	dir   *os.File
	audio *audioDir
}

func (h *home) databasePath() string { return filepath.Join(h.path, databaseName) }

func (h *home) close() error {
	var audioErr error
	if h.audio != nil {
		audioErr = errors.Join(h.audio.dir.Close(), h.audio.root.Close())
	}
	return errors.Join(audioErr, h.root.Close(), h.dir.Close())
}

func createHome(path string) (*home, error) {
	err := os.Mkdir(path, dirMode)
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}

	h, err := lockHome(path)
	if err != nil {
		return nil, err
	}
	if err := h.start(); err != nil {
		return nil, errors.Join(err, h.close())
	}
	return h, nil
}

// start makes the audio directory in a home that must hold nothing yet.
func (h *home) start() error {
	entries, err := fs.ReadDir(h.root.FS(), ".")
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty", h.path)
	}

	if err := h.root.Mkdir(audioName, dirMode); err != nil {
		return err
	}
	if err := h.dir.Sync(); err != nil {
		return err
	}
	return h.openAudio()
}

func openHome(path string) (*home, error) {
	h, err := lockHome(path)
	if err != nil {
		return nil, err
	}
	if err := h.check(); err != nil {
		return nil, errors.Join(err, h.close())
	}
	return h, nil
}

// check refuses a home without a private database and audio directory.
func (h *home) check() error {
	info, err := h.root.Lstat(databaseName)
	if err != nil {
		return fmt.Errorf("find the database: %w", err)
	}
	if err := requirePrivateFile(h.databasePath(), info); err != nil {
		return err
	}
	return h.openAudio()
}

// lockHome opens the directory at path for this archive alone. Two writers
// would take each other's unfinished work for the remains of a crash.
func lockHome(path string) (*home, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if dirErr := requirePrivateDir(path, info); dirErr != nil {
		return nil, dirErr
	}

	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	h := &home{path: path, root: root, dir: dir}
	if err := lock(dir); err != nil {
		return nil, errors.Join(fmt.Errorf("%s is in use: %w", path, err), h.close())
	}
	return h, nil
}

func lock(dir *os.File) error {
	conn, err := dir.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	err = conn.Control(func(fd uintptr) { lockErr = syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB) })
	return errors.Join(err, lockErr)
}

func (h *home) openAudio() error {
	info, err := h.root.Lstat(audioName)
	if err != nil {
		return fmt.Errorf("find the audio directory: %w", err)
	}
	if dirErr := requirePrivateDir(filepath.Join(h.path, audioName), info); dirErr != nil {
		return dirErr
	}

	root, err := h.root.OpenRoot(audioName)
	if err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return errors.Join(err, root.Close())
	}
	h.audio = &audioDir{root: root, dir: dir}
	return nil
}

func requirePrivateDir(path string, info fs.FileInfo) error {
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	return requirePrivate(path, info)
}

func requirePrivateFile(path string, info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return requirePrivate(path, info)
}

func requirePrivate(path string, info fs.FileInfo) error {
	if info.Mode().Perm()&othersAccess != 0 {
		return fmt.Errorf("other users can access %s: its mode is %v", path, info.Mode())
	}
	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// audioDir holds the audio files. No name leads out of it.
type audioDir struct {
	root *os.Root
	dir  *os.File
	// before runs ahead of each step that changes or syncs the directory, and
	// an error from it fails the step. Only tests set it, to look at the
	// archive as a crash at that moment would leave it.
	before func(step string) error
}

func (d *audioDir) step(name string) error {
	if d.before == nil {
		return nil
	}
	return d.before(name)
}

func liveName(id string) string { return id + audioSuffix }

// stagedName is where p's audio is written before it has its live name.
func stagedName(p *database.PendingAudio) string {
	return p.ID + "." + hex.EncodeToString(p.Sha256) + stagedSuffix
}

// requireFree refuses to reserve an id while anything has one of its names.
func (d *audioDir) requireFree(p *database.PendingAudio) error {
	for _, name := range []string{liveName(p.ID), stagedName(p)} {
		_, err := d.root.Lstat(name)
		if err == nil {
			return fmt.Errorf("%w: %s exists", ErrIDTaken, name)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// publish writes the reserved audio and gives it its live name once it is
// whole. A link never replaces a file, which a rename would.
//
// The staged file goes whether or not publishing succeeds. While publish holds
// it open, the file is known to be the archive's however little of it is
// written; after a crash only a whole one can be told from a stranger's.
func (d *audioDir) publish(p *database.PendingAudio, opus []byte) error {
	staged := stagedName(p)
	if err := d.step("create"); err != nil {
		return err
	}
	file, err := d.root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}

	err = d.fill(file, opus)
	if err == nil {
		err = d.link(staged, file, liveName(p.ID))
	}
	err = errors.Join(err, d.unlinkOwn(staged, file), file.Close())
	if err != nil {
		return err
	}
	return d.sync()
}

func (d *audioDir) fill(file *os.File, opus []byte) error {
	if err := d.step("write"); err != nil {
		return err
	}
	if _, err := file.Write(opus); err != nil {
		return err
	}
	if err := d.step("sync file"); err != nil {
		return err
	}
	return file.Sync()
}

func (d *audioDir) link(staged string, file *os.File, live string) error {
	if err := d.step("link"); err != nil {
		return err
	}
	if err := d.requireOwn(staged, file); err != nil {
		return err
	}
	return d.root.Link(staged, live)
}

func (d *audioDir) unlinkOwn(name string, file *os.File) error {
	if err := d.requireOwn(name, file); err != nil {
		return err
	}
	return d.unlink(name)
}

// requireOwn checks that name still is the open file.
func (d *audioDir) requireOwn(name string, file *os.File) error {
	own, err := file.Stat()
	if err != nil {
		return err
	}
	found, err := d.root.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(own, found) {
		return fmt.Errorf("%s is left alone: another file replaced it", name)
	}
	return nil
}

func (d *audioDir) unlink(name string) error {
	if err := d.step("unlink"); err != nil {
		return err
	}
	return d.root.Remove(name)
}

func (d *audioDir) sync() error {
	if err := d.step("sync directory"); err != nil {
		return err
	}
	return d.dir.Sync()
}

// checkLive checks that a recording has its own audio, and in private.
func (d *audioDir) checkLive(rec *database.ListRecordingAudioRow) error {
	if len(rec.AudioSha256) == 0 {
		return errors.New("no digest identifies its audio, because an older release stored it")
	}

	name := liveName(rec.ID)
	info, err := d.root.Lstat(name)
	if err != nil {
		return err
	}
	if err := requirePrivateFile(name, info); err != nil {
		return err
	}
	return d.verify(name, info, rec.AudioBytes, rec.AudioSha256)
}

// remove deletes the files that p stands for. It succeeds when they are gone
// already, and leaves a file whose content is not p's audio.
func (d *audioDir) remove(p *database.PendingAudio) error {
	err := d.removeVerified(liveName(p.ID), p)
	if p.Kind == creation {
		err = errors.Join(err, d.removeVerified(stagedName(p), p))
	}
	return err
}

func (d *audioDir) removeVerified(name string, p *database.PendingAudio) error {
	info, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := d.verify(name, info, p.AudioBytes, p.Sha256); err != nil {
		return fmt.Errorf("%s is left alone: %w", name, err)
	}
	return d.unlink(name)
}

// verify checks that name, which info describes, is a file with exactly the
// audio that size and digest identify. The size bounds what is read.
func (d *audioDir) verify(name string, info fs.FileInfo, size int64, digest []byte) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() != size {
		return fmt.Errorf("%s holds %d bytes and not %d", name, info.Size(), size)
	}

	file, err := d.root.Open(name)
	if err != nil {
		return err
	}
	found := sha256.New()
	_, copyErr := io.Copy(found, file)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if !bytes.Equal(found.Sum(nil), digest) {
		return fmt.Errorf("%s holds other content than was stored", name)
	}
	return nil
}
