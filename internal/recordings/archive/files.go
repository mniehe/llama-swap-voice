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
	// witnessSuffix ends the second name that proves whose an audio file is.
	witnessSuffix = ".witness"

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

// witnessName is a second name of the file that the archive wrote for id. It
// lasts as long as that file. A file that somebody else puts at another name
// is not the same file, whatever it holds.
func witnessName(id string) string { return id + witnessSuffix }

// namesOf returns every name that p's file can have.
func namesOf(p *database.PendingAudio) []string {
	if p.Kind == deletion {
		return []string{liveName(p.ID), witnessName(p.ID)}
	}
	return []string{liveName(p.ID), stagedName(p), witnessName(p.ID)}
}

// identityOf tells the file that info describes from every other file. The
// system gives the inode number of a deleted file to a new one, so the time of
// the last write is a part of it too.
func identityOf(info fs.FileInfo) (string, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("the system does not tell the inode of %s", info.Name())
	}
	return fmt.Sprintf("%d-%d", stat.Ino, info.ModTime().UnixNano()), nil
}

// lstat returns nil when nothing has the name.
func (d *audioDir) lstat(name string) (fs.FileInfo, error) {
	info, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return info, err
}

// requireFree refuses to reserve an id while anything has one of its names.
func (d *audioDir) requireFree(p *database.PendingAudio) error {
	for _, name := range namesOf(p) {
		info, err := d.lstat(name)
		if err != nil {
			return err
		}
		if info != nil {
			return fmt.Errorf("%w: %s exists", ErrIDTaken, name)
		}
	}
	return nil
}

// publish writes the reserved audio and gives it its live name once it is
// whole. A link never replaces a file, which a rename would.
//
// It sets p.Identity from the open file, also when it fails after creating
// it, and leaves what it made to the cleanup.
func (d *audioDir) publish(p *database.PendingAudio, opus []byte) error {
	if err := d.step("create"); err != nil {
		return err
	}
	file, err := d.root.OpenFile(stagedName(p), os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}

	err = d.place(p, file, opus)
	info, statErr := file.Stat()
	if statErr == nil {
		p.Identity, statErr = identityOf(info)
	}
	return errors.Join(err, statErr, file.Close())
}

func (d *audioDir) place(p *database.PendingAudio, file *os.File, opus []byte) error {
	staged, live, witness := stagedName(p), liveName(p.ID), witnessName(p.ID)
	// Before the first byte, so that a crash during the write leaves a file
	// that is known to be the archive's.
	if err := d.link("witness", file, staged, witness); err != nil {
		return err
	}
	if err := d.fill(file, opus); err != nil {
		return err
	}
	if err := d.link("link", file, staged, live); err != nil {
		return err
	}

	if err := d.step("unlink"); err != nil {
		return err
	}
	if err := d.requireOwn(staged, file); err != nil {
		return err
	}
	if err := d.root.Remove(staged); err != nil {
		return err
	}
	if err := d.sync(); err != nil {
		return err
	}
	return errors.Join(d.requireOwn(live, file), d.requireOwn(witness, file))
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

// link gives the open file, which has the name from, the name to as well.
func (d *audioDir) link(step string, file *os.File, from, to string) error {
	if err := d.step(step); err != nil {
		return err
	}
	if err := d.requireOwn(from, file); err != nil {
		return err
	}
	return d.root.Link(from, to)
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
		return fmt.Errorf("another file replaced %s", name)
	}
	return nil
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
	if privateErr := requirePrivateFile(name, info); privateErr != nil {
		return privateErr
	}
	witness, err := d.root.Lstat(witnessName(rec.ID))
	if err != nil {
		return err
	}
	if !os.SameFile(info, witness) {
		return fmt.Errorf("%s and %s are not one file: another file replaced one of them, or a copy of the archive did not keep hard links", name, witnessName(rec.ID))
	}
	return d.verify(name, info, rec.AudioBytes, rec.AudioSha256)
}

// identify returns the identity of p's file when the witness proves it by
// being the same file as another of p's names, and nothing otherwise.
func (d *audioDir) identify(p *database.PendingAudio) (string, error) {
	witness, err := d.lstat(witnessName(p.ID))
	if err != nil || witness == nil {
		return "", err
	}
	for _, name := range namesOf(p) {
		if name == witnessName(p.ID) {
			continue
		}
		info, err := d.lstat(name)
		if err != nil {
			return "", err
		}
		if info != nil && os.SameFile(info, witness) {
			return identityOf(witness)
		}
	}
	return "", nil
}

// remove deletes the file that p stands for from all of its names. It
// succeeds when they are free already. A name that anything else has stops
// it, and it looks at all of them again before each deletion.
func (d *audioDir) remove(p *database.PendingAudio) error {
	for {
		if err := d.step("unlink"); err != nil {
			return err
		}
		name, err := d.nextOwned(p)
		if err != nil || name == "" {
			return err
		}
		if err := d.root.Remove(name); err != nil {
			return err
		}
	}
}

// nextOwned returns the first name that p's file has, once it has checked that
// no other file has one of p's names.
func (d *audioDir) nextOwned(p *database.PendingAudio) (first string, err error) {
	for _, name := range namesOf(p) {
		info, err := d.lstat(name)
		if err != nil {
			return "", err
		}
		if info == nil {
			continue
		}
		if err := d.requireOwned(p, name, info); err != nil {
			return "", fmt.Errorf("%s is left alone: %w", name, err)
		}
		if first == "" {
			first = name
		}
	}
	return first, nil
}

// requireOwned checks that name, which info describes, is the file that the
// archive wrote for p.
func (d *audioDir) requireOwned(p *database.PendingAudio, name string, info fs.FileInfo) error {
	if p.Identity == "" {
		return errors.New("nothing proves that the archive wrote it")
	}
	identity, err := identityOf(info)
	if err != nil {
		return err
	}
	if identity != p.Identity {
		return errors.New("it is not the file that the archive wrote, or was changed since")
	}
	if p.Kind == creation && name != liveName(p.ID) {
		// It may be half written.
		return nil
	}
	return d.verify(name, info, p.AudioBytes, p.Sha256)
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
