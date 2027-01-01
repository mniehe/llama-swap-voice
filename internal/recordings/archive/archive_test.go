package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mniehe/llama-swap-voice/internal/database"
)

const (
	keptID     = "20261125T153000Z-1a2b3c4d"
	victimID   = "20261125T153001Z-5e6f7a8b"
	incomingID = "20261125T153002Z-9c0d1e2f"
	strangerID = "20261125T153003Z-00112233"

	aside = "-old"

	privateDir  = 0o700
	readOnlyDir = 0o500
	sharedDir   = 0o755
	privateFile = 0o600
	sharedFile  = 0o644
)

var (
	errRefused = errors.New("refused")
	errDisk    = errors.New("the disk failed")
	// errKilled ends a change like the death of its process.
	errKilled = errors.New("killed")

	// The sizes differ, so a sum of bytes says whose they are.
	audioOf = map[string][]byte{
		keptID:     bytes.Repeat([]byte("kept"), 100),
		victimID:   bytes.Repeat([]byte("victim"), 200),
		incomingID: bytes.Repeat([]byte("incoming"), 400),
	}
)

func sizeOf(id string) int64 { return int64(len(audioOf[id])) }

func recording(id string) *database.InsertRecordingParams {
	return &database.InsertRecordingParams{
		ID:         id,
		AtSeconds:  1795620600,
		AtNanos:    123456789,
		DurationMs: 2140,
		Source:     "wyoming",
		Transcript: "Transcript of " + id,
		Validation: "unverified",
		Revision:   "revision-1",
	}
}

// otherBytes are as long as the audio of id and differ from it.
func otherBytes(id string) []byte { return bytes.Repeat([]byte("x"), len(audioOf[id])) }

// replaceByLink moves the file at path aside and puts a link to it there,
// which has the file's content and, padded, its size.
func replaceByLink(path string, size int64) error {
	target := filepath.Base(path) + aside
	padding := strings.Repeat("./", max(0, int(size)-len(target))/2)
	return errors.Join(os.Rename(path, path+aside), os.Symlink(padding+target, path))
}

func audioPath(dir, id string) string { return filepath.Join(dir, "audio", id+".opus") }

// stagedPath is where the audio of id is written before it is published.
func stagedPath(dir, id string) string {
	return filepath.Join(dir, "audio", fmt.Sprintf("%s.%x.tmp", id, sha256.Sum256(audioOf[id])))
}

func closeArchive(t *testing.T, a *Archive) {
	t.Helper()
	require.NoError(t, a.Close(context.Background()))
}

func openArchive(t *testing.T, dir string) *Archive {
	t.Helper()
	a, err := Open(t.Context(), dir, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	return a
}

func add(t *testing.T, a *Archive, ids ...string) {
	t.Helper()
	for _, id := range ids {
		require.NoError(t, a.Add(t.Context(), recording(id), audioOf[id], nil))
	}
}

// evict is an admission that makes room by deleting victims.
func evict(victims ...string) Admission {
	return func(Sizes) ([]string, error) { return victims, nil }
}

func addIncoming(ctx context.Context, a *Archive, admit Admission) error {
	return a.Add(ctx, recording(incomingID), audioOf[incomingID], admit)
}

// newArchive creates an archive with the kept recording and the victim.
func newArchive(t *testing.T) (a *Archive, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "archive")
	a, err := Create(t.Context(), dir)
	require.NoError(t, err)
	add(t, a, keptID, victimID)
	return a, dir
}

// strangers are files that the archive did not make, by path in its directory.
var strangers = map[string]string{
	"notes.txt":                                  "notes",
	"audio/notes.txt":                            "notes",
	"audio/" + strangerID + ".opus":              "audio of nobody",
	"audio/" + incomingID + ".json":              "{}",
	"audio/" + incomingID + ".opus.123.tmp":      "a draft of another program",
	"audio/" + keptID + ".opus.bak":              "a copy",
	"audio/20261125T153003Z-00112233.0a1b2c.tmp": "a draft without a reservation",
	// A deletion must not take a draft for its own, whatever it holds.
	stagedPath("", victimID): string(audioOf[victimID]),
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), privateFile))
	}
}

// tree returns the content of every file under dir, and the target of every
// symbolic link.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			files[name] = "directory"
		case entry.Type() == fs.ModeSymlink:
			files[name], err = os.Readlink(path)
		default:
			var content []byte
			content, err = os.ReadFile(path)
			files[name] = string(content)
		}
		return err
	}))
	return files
}

// requireHolds checks that the closed archive in dir holds exactly the
// recordings ids, each with its own metadata and audio, and the files others,
// and that it owes no deletion.
func requireHolds(t *testing.T, dir string, others map[string]string, ids ...string) {
	t.Helper()
	files := tree(t, dir)
	require.Contains(t, files, "recordings.sqlite")
	delete(files, "recordings.sqlite")
	want := map[string]string{".": "directory", "audio": "directory"}
	maps.Copy(want, others)
	for _, id := range ids {
		want["audio/"+id+".opus"] = string(audioOf[id])
	}
	require.Equal(t, want, files)

	db, err := database.OpenExisting(t.Context(), filepath.Join(dir, "recordings.sqlite"))
	require.NoError(t, err)
	defer func() { assert.NoError(t, db.Close(context.Background())) }()
	require.NoError(t, db.WithTx(t.Context(), func(q *database.Queries) error {
		rows, listErr := q.ListRecordings(t.Context())
		assert.Len(t, rows, len(ids))
		for _, id := range ids {
			expected := *recording(id)
			digest := sha256.Sum256(audioOf[id])
			expected.AudioBytes, expected.AudioSha256 = sizeOf(id), digest[:]
			got, getErr := q.GetRecording(t.Context(), id)
			require.NoError(t, getErr)
			assert.Equal(t, database.Recording(expected), got)
		}
		pending, pendingErr := q.ListPendingAudio(t.Context())
		assert.Empty(t, pending)
		return errors.Join(listErr, pendingErr)
	}))
}

func unreclaimed(t *testing.T, a *Archive) int64 {
	t.Helper()
	size, err := a.UnreclaimedBytes(t.Context())
	require.NoError(t, err)
	return size
}

const (
	adding   = "add with eviction"
	refusing = "add refused"
	deleting = "delete"
)

// change is an operation that changes files.
type change struct {
	run func(ctx context.Context, a *Archive) error
	// err is the error of the change when nothing disturbs it.
	err error
	// after is what the archive then holds.
	after []string
	// charged is the recording whose files a failure before the commit leaves
	// behind, if any.
	charged string
}

var changes = map[string]*change{
	adding: {
		run:     func(ctx context.Context, a *Archive) error { return addIncoming(ctx, a, evict(victimID)) },
		after:   []string{keptID, incomingID},
		charged: incomingID,
	},
	refusing: {
		run: func(ctx context.Context, a *Archive) error {
			return addIncoming(ctx, a, func(Sizes) ([]string, error) { return []string{victimID}, errRefused })
		},
		err:     errRefused,
		after:   []string{keptID, victimID},
		charged: incomingID,
	},
	deleting: {
		run:   func(ctx context.Context, a *Archive) error { return a.Delete(ctx, victimID) },
		after: []string{keptID},
	},
}

func (c *change) requireUndisturbed(t *testing.T, err error) {
	t.Helper()
	if c.err == nil {
		require.NoError(t, err)
		return
	}
	require.ErrorIs(t, err, c.err)
	assert.NotErrorIs(t, err, ErrCleanupPending)
}

// runUntil makes the change and closes the archive. The change ends without
// any cleanup, like a process that is killed, just before the first step for
// which dies is true.
func (c *change) runUntil(t *testing.T, a *Archive, dies func(step string) bool) (died bool) {
	t.Helper()
	a.home.audio.before = func(step string) error {
		if dies(step) {
			panic(errKilled)
		}
		return nil
	}
	defer func() {
		if cause := recover(); cause != nil {
			if cause != any(errKilled) {
				panic(cause)
			}
			died = true
		}
		closeArchive(t, a)
	}()
	c.requireUndisturbed(t, c.run(t.Context(), a))
	return false
}

// interrupted returns the directory of an archive whose process was killed
// just before the first step of a change that has this name.
func interrupted(t *testing.T, name, step string) (dir string) {
	t.Helper()
	a, dir := newArchive(t)
	require.True(t, changes[name].runUntil(t, a, func(next string) bool { return next == step }))
	return dir
}

func TestCreate_FreshDirectory_KeepsRecordingsPrivate(t *testing.T) {
	a, dir := newArchive(t)
	closeArchive(t, a)
	closeArchive(t, openArchive(t, dir))

	requireHolds(t, dir, nil, keptID, victimID)
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		require.NoError(t, err)
		info, err := entry.Info()
		require.NoError(t, err)
		assert.Zero(t, info.Mode().Perm()&0o077, "%s is open to others: %s", path, info.Mode())
		return nil
	}))
}

func TestCreate_DirectoryNotFresh_RefusedUnchanged(t *testing.T) {
	tests := map[string]func(t *testing.T, dir string){
		"audio without a database": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "audio"), privateDir))
			require.NoError(t, os.WriteFile(audioPath(dir, keptID), audioOf[keptID], privateFile))
		},
		"unrelated file": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Mkdir(dir, privateDir))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), nil, privateFile))
		},
		"open to others": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Mkdir(dir, privateDir))
			require.NoError(t, os.Chmod(dir, sharedDir))
		},
		"symbolic link": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Mkdir(dir+"-target", privateDir))
			require.NoError(t, os.Symlink(dir+"-target", dir))
		},
	}
	for name, prepare := range tests {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "archive")
			prepare(t, dir)
			before := tree(t, parent)

			_, err := Create(t.Context(), dir)

			require.Error(t, err)
			assert.Equal(t, before, tree(t, parent))
		})
	}
}

func alter(t *testing.T, dir, statement string, args ...any) {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "recordings.sqlite"))
	require.NoError(t, err)
	_, err = raw.ExecContext(t.Context(), statement, args...)
	require.NoError(t, errors.Join(err, raw.Close()))
}

// Each case starts with an interrupted adding, so a recovery that ran before
// the checks would delete its draft.
func TestOpen_UnsafeOrInconsistent_RefusedUnchanged(t *testing.T) {
	linked := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, replaceByLink(path, 0))
	}
	tests := map[string]struct {
		damage func(t *testing.T, dir string)
		want   string
	}{
		"no archive":        {func(t *testing.T, dir string) { require.NoError(t, os.RemoveAll(dir)) }, "no such file"},
		"archive open":      {func(t *testing.T, dir string) { require.NoError(t, os.Chmod(dir, sharedDir)) }, "other users"},
		"archive is a link": {linked, "not a directory"},
		"no database":       {func(t *testing.T, dir string) { require.NoError(t, os.Remove(filepath.Join(dir, "recordings.sqlite"))) }, "recordings.sqlite"},
		"empty database": {func(t *testing.T, dir string) {
			require.NoError(t, os.Truncate(filepath.Join(dir, "recordings.sqlite"), 0))
		}, "no schema"},
		"database open": {func(t *testing.T, dir string) {
			require.NoError(t, os.Chmod(filepath.Join(dir, "recordings.sqlite"), sharedFile))
		}, "other users"},
		"no audio directory": {func(t *testing.T, dir string) { require.NoError(t, os.RemoveAll(filepath.Join(dir, "audio"))) }, "audio"},
		"audio open":         {func(t *testing.T, dir string) { require.NoError(t, os.Chmod(filepath.Join(dir, "audio"), sharedDir)) }, "other users"},
		"audio is a link":    {func(t *testing.T, dir string) { linked(t, filepath.Join(dir, "audio")) }, "not a directory"},
		"recording lost":     {func(t *testing.T, dir string) { require.NoError(t, os.Remove(audioPath(dir, keptID))) }, keptID},
		"recording altered": {func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(audioPath(dir, keptID), otherBytes(keptID), privateFile))
		}, keptID},
		// The upgrade of a version 1 database leaves its recordings like this.
		"recording without a digest": {func(t *testing.T, dir string) {
			t.Helper()
			alter(t, dir, "UPDATE recordings SET audio_sha256 = NULL WHERE id = ?", keptID)
		}, "no digest"},
		"recording cut":  {func(t *testing.T, dir string) { require.NoError(t, os.Truncate(audioPath(dir, keptID), 7)) }, keptID},
		"recording open": {func(t *testing.T, dir string) { require.NoError(t, os.Chmod(audioPath(dir, keptID), sharedFile)) }, keptID},
		"recording is a link": {func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, replaceByLink(audioPath(dir, keptID), sizeOf(keptID)))
		}, "not a regular file"},
		"recording with another name": {func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Rename(audioPath(dir, keptID), audioPath(dir, "kept")))
			alter(t, dir, "UPDATE recordings SET id = 'kept' WHERE id = ?", keptID)
		}, ErrInvalidID.Error()},
		"pending outside": {func(t *testing.T, dir string) {
			alter(t, dir, "INSERT INTO pending_audio VALUES ('../outside', 'deletion', 1, zeroblob(32))")
		}, "../outside"},
		"recording pending": {func(t *testing.T, dir string) {
			alter(t, dir, "INSERT INTO pending_audio SELECT id, 'deletion', audio_bytes, audio_sha256 FROM recordings WHERE id = ?", keptID)
		}, keptID},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := interrupted(t, adding, "link")
			tt.damage(t, dir)
			before := tree(t, filepath.Dir(dir))

			_, err := Open(t.Context(), dir, slog.New(slog.DiscardHandler))

			require.ErrorContains(t, err, tt.want)
			assert.Equal(t, before, tree(t, filepath.Dir(dir)))
		})
	}
}

func TestInvalidID_RefusedBeforeAnyPath(t *testing.T) {
	a, dir := newArchive(t)
	defer closeArchive(t, a)
	before := tree(t, dir)

	for _, id := range []string{"", "../" + incomingID, incomingID + "/../x", "20261399T000000Z-00000000", "20261125T153002Z-9C0D1E2F"} {
		require.ErrorIs(t, a.Add(t.Context(), recording(id), audioOf[incomingID], nil), ErrInvalidID, "add %q", id)
		require.ErrorIs(t, a.Delete(t.Context(), id), ErrInvalidID, "delete %q", id)
	}

	assert.Equal(t, before, tree(t, dir))
}

func TestAdd_IDTaken_RefusedUnchanged(t *testing.T) {
	tests := map[string]func(t *testing.T, dir string){
		"by a recording": func(t *testing.T, dir string) {
			t.Helper()
			alter(t, dir, "UPDATE recordings SET id = ? WHERE id = ?", incomingID, victimID)
		},
		"by a pending deleting": func(t *testing.T, dir string) {
			t.Helper()
			alter(t, dir, "INSERT INTO pending_audio VALUES (?, 'deletion', 1, zeroblob(32))", incomingID)
		},
		"by an unknown file": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(audioPath(dir, incomingID), []byte("unknown"), privateFile))
		},
		"by an unknown draft": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.WriteFile(stagedPath(dir, incomingID), audioOf[incomingID], privateFile))
		},
		"by a dangling link": func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Symlink("nowhere", audioPath(dir, incomingID)))
		},
	}
	for name, occupy := range tests {
		t.Run(name, func(t *testing.T) {
			a, dir := newArchive(t)
			defer closeArchive(t, a)
			occupy(t, dir)
			before := tree(t, dir)

			err := addIncoming(t.Context(), a, nil)

			require.ErrorIs(t, err, ErrIDTaken)
			assert.Equal(t, before, tree(t, dir))
		})
	}
}

func isLive(t *testing.T, dir, id string) (live bool) {
	t.Helper()
	db, err := database.OpenExisting(t.Context(), filepath.Join(dir, "recordings.sqlite"))
	require.NoError(t, err)
	require.NoError(t, db.WithTx(t.Context(), func(q *database.Queries) error {
		_, getErr := q.GetRecording(t.Context(), id)
		live = getErr == nil
		return nil
	}))
	require.NoError(t, db.Close(context.Background()))
	return live
}

// disk follows what a power loss would leave in the audio directory: the names
// of the last sync, and nothing in a file whose content was not synced by then.
type disk struct {
	audio string
	// synced has a hard link to each file that had a name at the last sync.
	synced string
	// unsynced says that a file was written and not synced since.
	unsynced bool
	empty    []string
}

func followDisk(t *testing.T, dir string) *disk {
	t.Helper()
	d := &disk{audio: filepath.Join(dir, "audio")}
	d.syncNames(t)
	return d
}

func linkAll(t *testing.T, from, to string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	require.NoError(t, err)
	for _, entry := range entries {
		require.NoError(t, os.Link(filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())))
		names = append(names, entry.Name())
	}
	return names
}

func (d *disk) syncNames(t *testing.T) {
	t.Helper()
	before := d.synced
	d.synced = t.TempDir()
	for _, name := range linkAll(t, d.audio, d.synced) {
		if _, err := os.Lstat(filepath.Join(before, name)); err != nil && d.unsynced {
			d.empty = append(d.empty, name)
		}
	}
}

// follow takes in a step that the archive makes.
func (d *disk) follow(t *testing.T, step string) {
	t.Helper()
	switch step {
	case "write":
		d.unsynced = true
	case "sync file":
		d.unsynced = false
	case "sync directory":
		d.syncNames(t)
	}
}

func (d *disk) losePower(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(d.audio)
	require.NoError(t, err)
	for _, entry := range entries {
		require.NoError(t, os.Remove(filepath.Join(d.audio, entry.Name())))
	}
	linkAll(t, d.synced, d.audio)
	for _, name := range d.empty {
		require.NoError(t, os.Truncate(filepath.Join(d.audio, name), 0))
	}
}

func TestChange_InterruptedAtEveryStep_RecoversToOneSide(t *testing.T) {
	for name, change := range changes {
		for _, powerLost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, power lost %t", name, powerLost), func(t *testing.T) {
				steps := 0
				for died := true; died; {
					steps++
					a, dir := newArchive(t)
					writeFiles(t, dir, strangers)
					onDisk := followDisk(t, dir)
					next, cause := 0, "the end"
					died = change.runUntil(t, a, func(step string) bool {
						next++
						if next == steps {
							cause = step
							return true
						}
						onDisk.follow(t, step)
						return false
					})
					t.Logf("interrupted before %s", cause)
					if powerLost {
						onDisk.losePower(t)
					}

					// The victim's row tells on which side of the commit it was.
					want := []string{keptID, victimID}
					if !died || !isLive(t, dir, victimID) {
						want = change.after
					}
					if cause == "sync file" && !powerLost {
						// A process can die in the middle of a write too.
						require.NoError(t, os.Truncate(stagedPath(dir, incomingID), sizeOf(incomingID)/2))
					}
					for range 2 {
						closeArchive(t, openArchive(t, dir))
						requireHolds(t, dir, strangers, want...)
					}
				}
				assert.Greater(t, steps, 2)
			})
		}
	}
}

// An operator restores a stopped archive with a tool that copies one file at a
// time, so a copy shares nothing with the original but names and content.
func TestOpen_CopiedFileByFile_ServesAndFinishesCleanup(t *testing.T) {
	tests := map[string]struct {
		change, step string
		live         []string
		pending      string
	}{
		"deletion pending": {deleting, "unlink", []string{keptID}, victimID + " deletion"},
		"draft pending":    {adding, "link", []string{keptID, victimID}, incomingID + " creation"},
		"creation pending": {adding, "unlink", []string{keptID, victimID}, incomingID + " creation"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			original := interrupted(t, tt.change, tt.step)
			writeFiles(t, original, strangers)
			dir := filepath.Join(t.TempDir(), "restored")
			for _, sub := range []string{dir, filepath.Join(dir, "audio")} {
				require.NoError(t, os.Mkdir(sub, privateDir))
			}
			files := tree(t, original)
			maps.DeleteFunc(files, func(_, content string) bool { return content == "directory" })
			writeFiles(t, dir, files)
			live, pending := stored(t, dir)
			require.Equal(t, tt.live, live)
			require.Equal(t, []string{tt.pending}, pending)

			for range 2 {
				a := openArchive(t, dir)
				assert.Zero(t, unreclaimed(t, a))
				closeArchive(t, a)
				requireHolds(t, dir, strangers, tt.live...)
			}
		})
	}
}

// failFrom makes every step from the nth on fail, or the nth alone.
func failFrom(a *Archive, n int, once bool) (reached func() bool) {
	step := 0
	a.home.audio.before = func(string) error {
		step++
		if step == n || step > n && !once {
			return errDisk
		}
		return nil
	}
	return func() bool { return step >= n }
}

func TestChange_EveryStepFails_ReportsChargesAndRecovers(t *testing.T) {
	for name, change := range changes {
		for _, once := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				failed := 0
				for n := 1; ; n++ {
					a, dir := newArchive(t)
					writeFiles(t, dir, strangers)
					reached := failFrom(a, n, once)

					err := change.run(t.Context(), a)

					if !reached() {
						change.requireUndisturbed(t, err)
						closeArchive(t, a)
						break
					}
					failed++
					require.ErrorIs(t, err, errDisk)
					committed := errors.Is(err, ErrCleanupPending)
					want, charge := change.after, sizeOf(victimID)
					if !committed {
						want, charge = []string{keptID, victimID}, sizeOf(change.charged)
						if once && !errors.Is(err, errRefused) {
							// Only the change failed, and its cleanup worked.
							charge = 0
						}
					}
					assert.Equal(t, charge, unreclaimed(t, a), "step %d", n)

					a.home.audio.before = nil
					require.NoError(t, a.Recover(t.Context()))
					assert.Zero(t, unreclaimed(t, a))
					closeArchive(t, a)
					requireHolds(t, dir, strangers, want...)
				}
				assert.Positive(t, failed)
			})
		}
	}
}

func TestDelete_UnlinkFails_ChargedOnceUntilRecovered(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	a, dir := newArchive(t)
	audioDir := filepath.Join(dir, "audio")
	require.NoError(t, os.Chmod(audioDir, readOnlyDir))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(audioDir, privateDir)) })

	require.ErrorIs(t, a.Delete(t.Context(), victimID), ErrCleanupPending)
	require.ErrorIs(t, a.Delete(t.Context(), victimID), ErrNotFound)
	require.Error(t, a.Recover(t.Context()))
	assert.Equal(t, sizeOf(victimID), unreclaimed(t, a))
	closeArchive(t, a)
	a = openArchive(t, dir)
	assert.Equal(t, sizeOf(victimID), unreclaimed(t, a))
	assert.FileExists(t, audioPath(dir, victimID))

	// A quota reads the sizes in the admission: the new recording counts as a
	// recording and not as a reservation too.
	require.NoError(t, os.Chmod(audioDir, privateDir))
	alter(t, dir, "INSERT INTO profiles (id, name) VALUES ('3f9a1c0b7d2e4a65', 'Anna')")
	require.NoError(t, addIncoming(t.Context(), a, func(sizes Sizes) ([]string, error) {
		audioBytes := map[string]int64{}
		for _, rec := range sizes.Recordings {
			audioBytes[rec.ID] = rec.AudioBytes
		}
		assert.Equal(t, map[string]int64{keptID: sizeOf(keptID), incomingID: sizeOf(incomingID)}, audioBytes)
		assert.Equal(t, sizeOf(victimID), sizes.UnreclaimedBytes)
		assert.EqualValues(t, 8+16+4, sizes.ProfileBytes)
		return nil, nil
	}))

	require.NoError(t, a.Recover(t.Context()))
	assert.Zero(t, unreclaimed(t, a))
	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID, incomingID)
}

func TestAdd_NotAdmitted_ChangesNothing(t *testing.T) {
	refuse := func(Sizes) ([]string, error) { return nil, errRefused }
	tests := map[string]struct {
		admit Admission
		spoil func(*database.InsertRecordingParams)
	}{
		"refused":                   {admit: refuse},
		"unknown victim":            {admit: evict(victimID, strangerID)},
		"victim named twice":        {admit: evict(victimID, victimID)},
		"victim is the new one":     {admit: evict(victimID, incomingID)},
		"metadata outside its form": {admit: evict(victimID), spoil: func(r *database.InsertRecordingParams) { r.Revision = "" }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a, dir := newArchive(t)
			rec := recording(incomingID)
			if tt.spoil != nil {
				tt.spoil(rec)
			}

			err := a.Add(t.Context(), rec, audioOf[incomingID], tt.admit)

			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrCleanupPending)
			assert.NotErrorIs(t, err, ErrUncertain)
			assert.Zero(t, unreclaimed(t, a))
			closeArchive(t, a)
			requireHolds(t, dir, nil, keptID, victimID)
		})
	}
}

func TestAdd_CancelledDuringAdmission_CleansUp(t *testing.T) {
	a, dir := newArchive(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := addIncoming(ctx, a, func(Sizes) ([]string, error) {
		cancel()
		return []string{victimID}, nil
	})

	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, ErrCleanupPending)
	assert.NotErrorIs(t, err, ErrUncertain)
	assert.Zero(t, unreclaimed(t, a), "a cancelled request suspended the archive or left a charge")
	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID, victimID)
}

// breakCommit makes SQLite refuse the commit of every transaction in which
// event happens. The statements of the transaction succeed, because SQLite
// checks a deferred foreign key only at the commit.
func breakCommit(t *testing.T, dir, event string) {
	t.Helper()
	alter(t, dir, "CREATE TABLE nobody (id TEXT PRIMARY KEY)")
	alter(t, dir, "CREATE TABLE broken (id TEXT REFERENCES nobody (id) DEFERRABLE INITIALLY DEFERRED)")
	alter(t, dir, "CREATE TRIGGER break_commit AFTER "+event+" BEGIN INSERT INTO broken VALUES ('x'); END")
}

const commitRefused = "commit transaction: constraint failed: FOREIGN KEY constraint failed"

func TestChange_CommitFails_SuspendsUntilRecovered(t *testing.T) {
	tests := map[string]struct {
		change, event string
		// published says that the new audio has its live name by then.
		published bool
	}{
		"reservation": {adding, "INSERT ON pending_audio", false},
		"metadata":    {adding, "INSERT ON recordings", true},
		"deletion":    {deleting, "DELETE ON recordings", false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a, dir := newArchive(t)
			audio := filepath.Join(dir, "audio")
			want := tree(t, audio)
			if tt.published {
				want[incomingID+".opus"] = string(audioOf[incomingID])
			}
			breakCommit(t, dir, tt.event)

			err := changes[tt.change].run(t.Context(), a)

			require.ErrorIs(t, err, ErrUncertain)
			require.ErrorContains(t, err, commitRefused)
			assert.NotErrorIs(t, err, ErrCleanupPending)
			require.ErrorIs(t, a.Delete(t.Context(), keptID), ErrSuspended)
			require.ErrorIs(t, addIncoming(t.Context(), a, nil), ErrSuspended)
			_, err = a.UnreclaimedBytes(t.Context())
			require.ErrorIs(t, err, ErrSuspended)
			assert.Equal(t, want, tree(t, audio))

			require.NoError(t, a.Recover(t.Context()))
			assert.Zero(t, unreclaimed(t, a))
			closeArchive(t, a)
			requireHolds(t, dir, nil, keptID, victimID)
		})
	}
}

// The deletion itself is committed; only the row that the cleanup leaves
// behind is in doubt.
func TestDelete_CommitOfCleanupFails_StillCommitted(t *testing.T) {
	a, dir := newArchive(t)
	breakCommit(t, dir, "DELETE ON pending_audio")

	err := a.Delete(t.Context(), victimID)

	require.ErrorIs(t, err, ErrCleanupPending)
	require.ErrorContains(t, err, commitRefused)
	assert.NotErrorIs(t, err, ErrUncertain)
	require.ErrorIs(t, a.Delete(t.Context(), keptID), ErrSuspended)

	alter(t, dir, "DROP TRIGGER break_commit")
	require.NoError(t, a.Recover(t.Context()))
	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID)
}

// stored returns the ids of the recordings and of the pending rows in dir, as
// a second connection reads them.
func stored(t *testing.T, dir string) (live, pending []string) {
	t.Helper()
	db, err := database.OpenExisting(t.Context(), filepath.Join(dir, "recordings.sqlite"))
	require.NoError(t, err)
	require.NoError(t, db.WithTx(t.Context(), func(q *database.Queries) error {
		recordings, listErr := q.ListRecordingAudio(t.Context())
		for _, rec := range recordings {
			live = append(live, rec.ID)
		}
		rows, pendingErr := q.ListPendingAudio(t.Context())
		for i := range rows {
			pending = append(pending, rows[i].ID+" "+rows[i].Kind)
		}
		return errors.Join(listErr, pendingErr)
	}))
	require.NoError(t, db.Close(context.Background()))
	return live, pending
}

// SQLite makes each of these commits, and only the archive does not hear of
// it. What the archive believed before says the opposite of the database.
func TestChange_CommitLandsUnacknowledged_SuspendsUntilRecovered(t *testing.T) {
	tests := map[string]struct {
		change string
		// commit is which commit of the change goes unacknowledged.
		commit        int
		uncertain     bool
		pendingChange bool
		live, pending []string
	}{
		"reservation":        {change: adding, commit: 1, uncertain: true, live: []string{keptID, victimID}, pending: []string{incomingID + " creation"}},
		"metadata":           {change: adding, commit: 2, uncertain: true, live: []string{keptID, incomingID}, pending: []string{victimID + " deletion"}},
		"cleanup of victim":  {change: adding, commit: 3, pendingChange: true, live: []string{keptID, incomingID}},
		"deletion":           {change: deleting, commit: 1, uncertain: true, live: []string{keptID}, pending: []string{victimID + " deletion"}},
		"cleanup of deleted": {change: deleting, commit: 2, pendingChange: true, live: []string{keptID}},
		"cleanup of refused": {change: refusing, commit: 2, live: []string{keptID, victimID}},
	}
	recoveries := map[string]func(t *testing.T, a *Archive, dir string) *Archive{
		"recover": func(t *testing.T, a *Archive, _ string) *Archive {
			t.Helper()
			require.NoError(t, a.Recover(t.Context()))
			return a
		},
		"restart": func(t *testing.T, a *Archive, dir string) *Archive {
			t.Helper()
			closeArchive(t, a)
			return openArchive(t, dir)
		},
	}
	for name, tt := range tests {
		for how, recoverArchive := range recoveries {
			t.Run(name+", "+how, func(t *testing.T) {
				a, dir := newArchive(t)
				audio := filepath.Join(dir, "audio")
				var atCommit map[string]string
				commits := 0
				a.committed = func() error {
					commits++
					if commits != tt.commit {
						return nil
					}
					atCommit = tree(t, audio)
					return errDisk
				}

				err := changes[tt.change].run(t.Context(), a)

				require.ErrorContains(t, err, errDisk.Error())
				assert.Equal(t, tt.uncertain, errors.Is(err, ErrUncertain))
				assert.Equal(t, tt.pendingChange, errors.Is(err, ErrCleanupPending))
				assert.Equal(t, atCommit, tree(t, audio), "a file went after the commit")
				live, pending := stored(t, dir)
				assert.Equal(t, tt.live, live)
				assert.Equal(t, tt.pending, pending)
				require.ErrorIs(t, a.Delete(t.Context(), keptID), ErrSuspended)
				require.ErrorIs(t, addIncoming(t.Context(), a, nil), ErrSuspended)

				a = recoverArchive(t, a, dir)
				assert.Zero(t, unreclaimed(t, a))
				closeArchive(t, a)
				requireHolds(t, dir, nil, tt.live...)
			})
		}
	}
}

// What the database says after an interruption is durable only once a commit
// has succeeded, so nothing may be deleted before.
func TestRecovery_NoCommitPossible_DeletesNothing(t *testing.T) {
	dir := interrupted(t, deleting, "unlink")
	breakCommit(t, dir, "UPDATE ON recoveries")
	before := tree(t, dir)

	_, err := Open(t.Context(), dir, slog.New(slog.DiscardHandler))

	require.ErrorContains(t, err, commitRefused)
	assert.Equal(t, before, tree(t, dir))

	alter(t, dir, "DROP TRIGGER break_commit")
	a := openArchive(t, dir)
	alter(t, dir, "CREATE TRIGGER break_commit AFTER UPDATE ON recoveries BEGIN INSERT INTO broken VALUES ('x'); END")
	require.ErrorContains(t, a.Recover(t.Context()), commitRefused)
	require.ErrorIs(t, a.Delete(t.Context(), keptID), ErrSuspended)
	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID)
}

func TestRecover_InterruptedAtEveryStep_NextOneFinishes(t *testing.T) {
	steps := 0
	for died := true; died; {
		steps++
		a, dir := newArchive(t)
		breakCommit(t, dir, "INSERT ON recordings")
		require.ErrorIs(t, addIncoming(t.Context(), a, nil), ErrUncertain)
		alter(t, dir, "DROP TRIGGER break_commit")
		recovery := change{run: func(ctx context.Context, a *Archive) error { return a.Recover(ctx) }}

		next := 0
		died = recovery.runUntil(t, a, func(string) bool {
			next++
			return next == steps
		})

		closeArchive(t, openArchive(t, dir))
		requireHolds(t, dir, nil, keptID, victimID)
	}
	assert.Greater(t, steps, 2)
}

func TestDelete_Unknown_NotFound(t *testing.T) {
	a, dir := newArchive(t)

	require.ErrorIs(t, a.Delete(t.Context(), strangerID), ErrNotFound)

	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID, victimID)
}

// A file at a path of a pending row that is not what the row says belongs to
// someone else.
func TestOpen_PendingPathHoldsAnotherFile_KeptAndCharged(t *testing.T) {
	writing := func(content []byte) func(string) error {
		return func(path string) error { return os.WriteFile(path, content, privateFile) }
	}
	directory := func(path string) error { return os.Mkdir(path, privateDir) }
	linkTo := func(id string) func(string) error {
		return func(path string) error { return replaceByLink(path, sizeOf(id)) }
	}
	tests := map[string]struct {
		change, step, id string
		path             func(dir, id string) string
		put              func(path string) error
	}{
		"reserved, a file":        {adding, "create", incomingID, audioPath, writing(otherBytes(incomingID))},
		"reserved, a directory":   {adding, "create", incomingID, audioPath, directory},
		"draft, a directory":      {adding, "create", incomingID, stagedPath, directory},
		"draft, a link":           {adding, "link", incomingID, stagedPath, linkTo(incomingID)},
		"deleted, a file":         {deleting, "unlink", victimID, audioPath, writing(otherBytes(victimID))},
		"deleted, a shorter file": {deleting, "unlink", victimID, audioPath, writing([]byte("other"))},
		"deleted, a link":         {deleting, "unlink", victimID, audioPath, linkTo(victimID)},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := interrupted(t, tt.change, tt.step)
			want, _ := stored(t, dir)
			path := tt.path(dir, tt.id)
			require.NoError(t, tt.put(path))
			before := tree(t, filepath.Join(dir, "audio"))

			for range 2 {
				a := openArchive(t, dir)
				require.ErrorContains(t, a.Recover(t.Context()), "left alone")
				assert.Equal(t, sizeOf(tt.id), unreclaimed(t, a))
				closeArchive(t, a)
				assert.Equal(t, before, tree(t, filepath.Join(dir, "audio")))
			}

			require.NoError(t, errors.Join(os.Remove(path), os.RemoveAll(path+aside)))
			closeArchive(t, openArchive(t, dir))
			requireHolds(t, dir, nil, want...)
		})
	}
}

// The names were free when the id was reserved, and neither may be written
// over when that has changed.
func TestAdd_FileAppearsAtItsPath_NeverReplaced(t *testing.T) {
	const other = "another file"
	tests := map[string]struct {
		step string
		path func(dir, id string) string
		// kept says that the file outlives the cleanup of the addition.
		kept bool
	}{
		"draft name taken": {"create", stagedPath, false},
		"live name taken":  {"link", audioPath, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a, dir := newArchive(t)
			path := tt.path(dir, incomingID)
			cleanups := 0
			a.home.audio.before = func(step string) error {
				switch step {
				case tt.step:
					return os.WriteFile(path, []byte(other), privateFile)
				case "unlink":
					cleanups++
					content, err := os.ReadFile(path)
					assert.Equal(t, other, string(content))
					return err
				}
				return nil
			}

			err := addIncoming(t.Context(), a, evict(victimID))

			require.ErrorIs(t, err, fs.ErrExist)
			assert.NotErrorIs(t, err, ErrCleanupPending)
			assert.Equal(t, 1, cleanups)
			a.home.audio.before = nil
			if tt.kept {
				require.ErrorContains(t, a.Recover(t.Context()), "left alone")
				assert.Equal(t, sizeOf(incomingID), unreclaimed(t, a))
				require.NoError(t, os.Remove(path))
				require.NoError(t, a.Recover(t.Context()))
			}
			assert.Zero(t, unreclaimed(t, a))
			closeArchive(t, a)
			requireHolds(t, dir, nil, keptID, victimID)
		})
	}
}

// The archive's own file holds other audio than it stored, so somebody may
// want what is there now.
func TestDelete_AudioChangedBefore_KeptAndCharged(t *testing.T) {
	a, dir := newArchive(t)
	require.NoError(t, os.WriteFile(audioPath(dir, victimID), otherBytes(victimID), privateFile))

	require.ErrorIs(t, a.Delete(t.Context(), victimID), ErrCleanupPending)

	assert.Equal(t, sizeOf(victimID), unreclaimed(t, a))
	closeArchive(t, a)
	assert.Equal(t, string(otherBytes(victimID)), tree(t, dir)[audioPath("", victimID)])
}

func TestOpen_DuringAdd_RefusedAndHarmless(t *testing.T) {
	a, dir := newArchive(t)
	a.home.audio.before = func(string) error {
		_, err := Open(t.Context(), dir, slog.New(slog.DiscardHandler))
		assert.ErrorContains(t, err, "in use")
		return nil
	}

	require.NoError(t, addIncoming(t.Context(), a, evict(victimID)))

	closeArchive(t, a)
	closeArchive(t, openArchive(t, dir))
	requireHolds(t, dir, nil, keptID, incomingID)
}

func TestRecover_DuringAdd_WaitsForIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "archive")
	synctest.Test(t, func(t *testing.T) {
		a, err := Create(t.Context(), dir)
		require.NoError(t, err)
		recovered := make(chan error, 1)
		a.home.audio.before = func(step string) error {
			if step == "link" {
				go func() { recovered <- a.Recover(context.Background()) }()
				synctest.Wait()
				assert.Empty(t, recovered, "a recovery ran during an adding")
			}
			return nil
		}

		require.NoError(t, addIncoming(t.Context(), a, nil))

		require.NoError(t, <-recovered)
		closeArchive(t, a)
	})
	requireHolds(t, dir, nil, incomingID)
}
