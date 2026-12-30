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

// snapshot copies dir as a process killed at this moment would leave it.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	return write(t, tree(t, dir))
}

// write makes a directory of files, as tree returns them.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "archive")
	for name, content := range files {
		path := filepath.Join(target, name)
		if content == "directory" {
			require.NoError(t, os.MkdirAll(path, privateDir))
			continue
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(path), privateDir))
		require.NoError(t, os.WriteFile(path, []byte(content), privateFile))
	}
	return target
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

// interrupted returns the directory of an archive whose process was killed
// just before the first step of a change that has this name.
func interrupted(t *testing.T, change, step string) (dir string) {
	t.Helper()
	a, live := newArchive(t)
	defer closeArchive(t, a)
	a.home.audio.before = func(next string) error {
		if next == step && dir == "" {
			dir = snapshot(t, live)
		}
		return nil
	}
	require.NoError(t, changes[change].run(t.Context(), a))
	require.NotEmpty(t, dir)
	return dir
}

// stagedPath is where the audio of id is written before it is published.
func stagedPath(dir, id string) string {
	return filepath.Join(dir, "audio", fmt.Sprintf("%s.%x.tmp", id, sha256.Sum256(audioOf[id])))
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
	drafted := interrupted(t, adding, "link")
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := snapshot(t, drafted)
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

const (
	adding   = "add with eviction"
	deleting = "delete"
)

// changes are the operations that change files, with the recordings the
// archive holds afterwards.
var changes = map[string]struct {
	run   func(ctx context.Context, a *Archive) error
	after []string
	// charged is the recording whose files a failure before the commit leaves
	// behind, if any.
	charged string
}{
	adding: {
		run:     func(ctx context.Context, a *Archive) error { return addIncoming(ctx, a, evict(victimID)) },
		after:   []string{keptID, incomingID},
		charged: incomingID,
	},
	deleting: {
		run:   func(ctx context.Context, a *Archive) error { return a.Delete(ctx, victimID) },
		after: []string{keptID},
	},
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

// image is a copy of an archive as an interruption would leave it.
type image struct{ cause, dir string }

// interruptions collects what a crash before each step of a change would
// leave: all that was written after the death of the process, and after a
// power loss only what was synced. The database syncs its own commits.
type interruptions struct {
	dir    string
	images []image
	// synced is the audio directory after its last sync.
	synced map[string]string
	// unsynced says that a file was written and not synced since.
	unsynced bool
}

func isAudio(name, _ string) bool { return strings.HasPrefix(name, "audio/") }

func (i *interruptions) observe(t *testing.T, step string) {
	t.Helper()
	files := tree(t, i.dir)
	audio := maps.Clone(files)
	maps.DeleteFunc(audio, func(name, content string) bool { return !isAudio(name, content) })
	if i.synced == nil {
		i.synced = audio
	}
	afterPowerLoss := maps.Clone(files)
	maps.DeleteFunc(afterPowerLoss, isAudio)
	maps.Copy(afterPowerLoss, i.synced)
	i.images = append(i.images,
		image{"killed before " + step, write(t, files)},
		image{"power lost before " + step, write(t, afterPowerLoss)})

	switch step {
	case "write":
		i.unsynced = true
	case "sync file":
		i.unsynced = false
	case "sync directory":
		for name := range audio {
			if _, known := i.synced[name]; !known && i.unsynced {
				audio[name] = ""
			}
		}
		i.synced = audio
	}
}

func TestChange_InterruptedAtEveryStep_RecoversToOneSide(t *testing.T) {
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			a, dir := newArchive(t)
			writeFiles(t, dir, strangers)
			crash := &interruptions{dir: dir}
			a.home.audio.before = func(step string) error {
				crash.observe(t, step)
				return nil
			}
			require.NoError(t, change.run(t.Context(), a))
			crash.observe(t, "the end")
			closeArchive(t, a)
			requireHolds(t, dir, strangers, change.after...)

			for _, left := range crash.images {
				// The victim's row tells on which side of the commit it was.
				want := []string{keptID, victimID}
				if !isLive(t, left.dir, victimID) {
					want = change.after
				}
				t.Log(left.cause)
				if hasPartialStage(t, left.dir) {
					// Nothing proves whose it is, so it takes a person to remove it.
					reopened := openArchive(t, left.dir)
					assert.Equal(t, sizeOf(incomingID), unreclaimed(t, reopened))
					closeArchive(t, reopened)
					require.NoError(t, os.Remove(stagedPath(left.dir, incomingID)))
				}
				for range 2 {
					closeArchive(t, openArchive(t, left.dir))
					requireHolds(t, left.dir, strangers, want...)
				}
			}
			assert.False(t, isLive(t, crash.images[len(crash.images)-1].dir, victimID))
		})
	}
}

// hasPartialStage reports whether dir holds the staged audio of the incoming
// recording, but not all of it.
func hasPartialStage(t *testing.T, dir string) bool {
	t.Helper()
	content, err := os.ReadFile(stagedPath(dir, incomingID))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	require.NoError(t, err)
	return !bytes.Equal(content, audioOf[incomingID])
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
						require.NoError(t, err)
						closeArchive(t, a)
						break
					}
					failed++
					require.ErrorIs(t, err, errDisk)
					committed := errors.Is(err, ErrCleanupPending)
					want, charge := change.after, sizeOf(victimID)
					if !committed {
						want, charge = []string{keptID, victimID}, sizeOf(change.charged)
						if once {
							// Nothing hinders the cleanup of the failed change.
							charge = 0
						}
					}
					assert.Equal(t, charge, unreclaimed(t, a), "step %d", n)

					a.home.audio.before = nil
					if hasPartialStage(t, dir) {
						assert.False(t, once, "a failed write left its file although the unlink worked")
						require.ErrorContains(t, a.Recover(t.Context()), "left alone")
						assert.Equal(t, charge, unreclaimed(t, a))
						require.NoError(t, os.Remove(stagedPath(dir, incomingID)))
					}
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

func TestDelete_Unknown_NotFound(t *testing.T) {
	a, dir := newArchive(t)

	require.ErrorIs(t, a.Delete(t.Context(), strangerID), ErrNotFound)

	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID, victimID)
}

// A file at the path of a pending row that is not the recorded audio belongs
// to someone else, whatever the row says.
func TestOpen_PendingPathHoldsAnotherFile_KeptAndCharged(t *testing.T) {
	writing := func(content []byte) func(string) error {
		return func(path string) error { return os.WriteFile(path, content, privateFile) }
	}
	tests := map[string]struct {
		change, step, id string
		path             func(dir, id string) string
		put              func(path string) error
	}{
		"reserved, a file":        {adding, "create", incomingID, audioPath, writing(otherBytes(incomingID))},
		"reserved, a directory":   {adding, "create", incomingID, audioPath, func(path string) error { return os.Mkdir(path, privateDir) }},
		"staging, a file":         {adding, "create", incomingID, stagedPath, writing(otherBytes(incomingID))},
		"staging, an empty file":  {adding, "create", incomingID, stagedPath, writing(nil)},
		"deleted, a file":         {deleting, "unlink", victimID, audioPath, writing(otherBytes(victimID))},
		"deleted, a shorter file": {deleting, "unlink", victimID, audioPath, writing([]byte("other"))},
		"deleted, a link": {deleting, "unlink", victimID, audioPath, func(path string) error {
			return replaceByLink(path, sizeOf(victimID))
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := interrupted(t, tt.change, tt.step)
			path := tt.path(dir, tt.id)
			require.NoError(t, tt.put(path))
			before := tree(t, filepath.Join(dir, "audio"))

			for range 2 {
				a := openArchive(t, dir)
				assert.Equal(t, sizeOf(tt.id), unreclaimed(t, a))
				closeArchive(t, a)
				assert.Equal(t, before, tree(t, filepath.Join(dir, "audio")))
			}

			require.NoError(t, errors.Join(os.Remove(path), os.RemoveAll(path+aside)))
			closeArchive(t, openArchive(t, dir))
			want := []string{keptID, victimID}
			if tt.change == deleting {
				want = []string{keptID}
			}
			requireHolds(t, dir, nil, want...)
		})
	}
}

func TestAdd_FileAppearsAtItsPath_KeptAndCharged(t *testing.T) {
	tests := map[string]struct {
		step string
		path func(dir, id string) string
		want string
	}{
		"staged name taken":    {"create", stagedPath, "file exists"},
		"staged file replaced": {"link", stagedPath, "another file replaced it"},
		"live name taken":      {"link", audioPath, "file exists"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a, dir := newArchive(t)
			before := tree(t, filepath.Join(dir, "audio"))
			taken := tt.path(dir, incomingID)
			before[filepath.Base(taken)] = "another file"
			a.home.audio.before = func(step string) error {
				if step != tt.step {
					return nil
				}
				other := filepath.Join(t.TempDir(), "other")
				return errors.Join(os.WriteFile(other, []byte("another file"), privateFile), os.Rename(other, taken))
			}

			err := addIncoming(t.Context(), a, evict(victimID))

			require.ErrorContains(t, err, tt.want)
			assert.NotErrorIs(t, err, ErrCleanupPending)
			assert.Equal(t, before, tree(t, filepath.Join(dir, "audio")))
			assert.Equal(t, sizeOf(incomingID), unreclaimed(t, a))
			closeArchive(t, a)
		})
	}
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
