package archive

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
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

	privateDir  = 0o700
	readOnlyDir = 0o500
	sharedDir   = 0o755
	privateFile = 0o600
	sharedFile  = 0o644
)

var (
	errRefused = errors.New("refused")
	errDisk    = errors.New("the disk failed")
	errLost    = errors.New("the answer was lost")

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
	return func(context.Context, *database.Queries) ([]string, error) { return victims, nil }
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
			expected.AudioBytes = sizeOf(id)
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
// just before the first step of an addition that has this name.
func interrupted(t *testing.T, step string) (dir string) {
	t.Helper()
	a, live := newArchive(t)
	defer closeArchive(t, a)
	a.home.audio.before = func(next string) error {
		if next == step && dir == "" {
			dir = snapshot(t, live)
		}
		return nil
	}
	require.NoError(t, addIncoming(t.Context(), a, nil))
	require.NotEmpty(t, dir)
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

// Each case starts with an interrupted addition, so a recovery that ran before
// the checks would delete its draft.
func TestOpen_UnsafeOrInconsistent_RefusedUnchanged(t *testing.T) {
	replaceByLink := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, os.Rename(path, path+"-target"))
		require.NoError(t, os.Symlink(path+"-target", path))
	}
	tests := map[string]struct {
		damage func(t *testing.T, dir string)
		want   string
	}{
		"no archive":        {func(t *testing.T, dir string) { require.NoError(t, os.RemoveAll(dir)) }, "no such file"},
		"archive open":      {func(t *testing.T, dir string) { require.NoError(t, os.Chmod(dir, sharedDir)) }, "other users"},
		"archive is a link": {replaceByLink, "not a directory"},
		"no database":       {func(t *testing.T, dir string) { require.NoError(t, os.Remove(filepath.Join(dir, "recordings.sqlite"))) }, "recordings.sqlite"},
		"empty database": {func(t *testing.T, dir string) {
			require.NoError(t, os.Truncate(filepath.Join(dir, "recordings.sqlite"), 0))
		}, "no schema"},
		"database open": {func(t *testing.T, dir string) {
			require.NoError(t, os.Chmod(filepath.Join(dir, "recordings.sqlite"), sharedFile))
		}, "other users"},
		"no audio directory":  {func(t *testing.T, dir string) { require.NoError(t, os.RemoveAll(filepath.Join(dir, "audio"))) }, "audio"},
		"audio open":          {func(t *testing.T, dir string) { require.NoError(t, os.Chmod(filepath.Join(dir, "audio"), sharedDir)) }, "other users"},
		"audio is a link":     {func(t *testing.T, dir string) { replaceByLink(t, filepath.Join(dir, "audio")) }, "not a directory"},
		"recording lost":      {func(t *testing.T, dir string) { require.NoError(t, os.Remove(audioPath(dir, keptID))) }, keptID},
		"recording cut":       {func(t *testing.T, dir string) { require.NoError(t, os.Truncate(audioPath(dir, keptID), 7)) }, keptID},
		"recording open":      {func(t *testing.T, dir string) { require.NoError(t, os.Chmod(audioPath(dir, keptID), sharedFile)) }, keptID},
		"recording is a link": {func(t *testing.T, dir string) { replaceByLink(t, audioPath(dir, keptID)) }, keptID},
		"recording with another name": {func(t *testing.T, dir string) {
			t.Helper()
			require.NoError(t, os.Rename(audioPath(dir, keptID), audioPath(dir, "kept")))
			alter(t, dir, "UPDATE recordings SET id = 'kept' WHERE id = ?", keptID)
		}, ErrInvalidID.Error()},
		"pending outside": {func(t *testing.T, dir string) {
			alter(t, dir, "INSERT INTO pending_audio (id, audio_bytes) VALUES ('../outside', 1)")
		}, "../outside"},
		"recording pending": {func(t *testing.T, dir string) {
			alter(t, dir, "INSERT INTO pending_audio (id, audio_bytes) SELECT id, audio_bytes FROM recordings WHERE id = ?", keptID)
		}, keptID},
	}
	drafted := interrupted(t, "link")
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
		"by a pending deletion": func(t *testing.T, dir string) {
			t.Helper()
			alter(t, dir, "INSERT INTO pending_audio (id, audio_bytes) VALUES (?, 1)", incomingID)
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

// changes are the operations that change files, with the recordings the
// archive holds afterwards.
var changes = map[string]struct {
	run   func(ctx context.Context, a *Archive) error
	after []string
	// charged is the recording whose files a failure before the commit leaves
	// behind, if any.
	charged string
}{
	"add with eviction": {
		run:     func(ctx context.Context, a *Archive) error { return addIncoming(ctx, a, evict(victimID)) },
		after:   []string{keptID, incomingID},
		charged: incomingID,
	},
	"delete": {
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
				for range 2 {
					closeArchive(t, openArchive(t, left.dir))
					requireHolds(t, left.dir, strangers, want...)
				}
			}
			assert.False(t, isLive(t, crash.images[len(crash.images)-1].dir, victimID))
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
	require.NoError(t, addIncoming(t.Context(), a, func(ctx context.Context, q *database.Queries) ([]string, error) {
		pending, pendingErr := q.SumPendingAudioBytes(ctx)
		assert.Equal(t, sizeOf(victimID), pending)
		sizes, sizesErr := q.ListRecordingSizes(ctx)
		assert.Len(t, sizes, 2)
		return nil, errors.Join(pendingErr, sizesErr)
	}))

	require.NoError(t, a.Recover(t.Context()))
	assert.Zero(t, unreclaimed(t, a))
	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID, incomingID)
}

func TestAdd_NotAdmitted_ChangesNothing(t *testing.T) {
	refuse := func(context.Context, *database.Queries) ([]string, error) { return nil, errRefused }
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

	err := addIncoming(ctx, a, func(context.Context, *database.Queries) ([]string, error) {
		cancel()
		return []string{victimID}, nil
	})

	require.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, ErrCleanupPending)
	closeArchive(t, a)
	requireHolds(t, dir, nil, keptID, victimID)
}

// commitFault says what becomes of one transaction whose commit fails.
type commitFault struct {
	lands bool
	// blind makes every later transaction fail too.
	blind bool
}

// failCommit makes the nth transaction from now report a failed commit.
func failCommit(a *Archive, n int, fault commitFault) {
	call := 0
	a.transact = func(ctx context.Context, fn func(*database.Queries) error) error {
		call++
		if call != n {
			if call > n && fault.blind {
				return errDisk
			}
			return a.db.WithTx(ctx, fn)
		}
		err := a.db.WithTx(ctx, func(q *database.Queries) error {
			if fnErr := fn(q); fnErr != nil {
				return fnErr
			}
			if !fault.lands {
				return errLost
			}
			return nil
		})
		return errors.Join(err, errLost)
	}
}

func TestChange_CommitReportsFailure_FollowsTheDatabase(t *testing.T) {
	steps := map[string]struct {
		change string
		// commit is the number of the transaction that fails.
		commit int
		// deciding says that this commit makes the change.
		deciding bool
	}{
		"reservation": {"add with eviction", 1, false},
		"metadata":    {"add with eviction", 2, true},
		"deletion":    {"delete", 1, true},
	}
	faults := map[string]commitFault{
		"landed":              {lands: true},
		"rolled back":         {},
		"landed, unread":      {lands: true, blind: true},
		"rolled back, unread": {blind: true},
	}
	for stepName, step := range steps {
		for faultName, fault := range faults {
			t.Run(stepName+" "+faultName, func(t *testing.T) {
				a, dir := newArchive(t)
				failCommit(a, step.commit, fault)
				change := changes[step.change]

				err := change.run(t.Context(), a)

				done := fault.lands && (step.deciding || !fault.blind)
				switch {
				case fault.blind:
					require.ErrorIs(t, err, ErrUncertain)
					done = fault.lands && step.deciding
				case done:
					require.NoError(t, err)
				default:
					require.ErrorIs(t, err, errLost)
					assert.NotErrorIs(t, err, ErrUncertain)
				}

				a.transact = a.db.WithTx
				require.NoError(t, a.Recover(t.Context()))
				closeArchive(t, a)
				want := []string{keptID, victimID}
				if done {
					want = change.after
				}
				requireHolds(t, dir, nil, want...)
			})
		}
	}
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
	sameSize := bytes.Repeat([]byte("x"), len(audioOf[incomingID]))
	deleted := func(t *testing.T) string {
		t.Helper()
		dir := interrupted(t, "create")
		alter(t, dir, "DELETE FROM pending_audio")
		alter(t, dir, "INSERT INTO pending_audio (id, audio_bytes) VALUES (?, ?)", incomingID, sizeOf(incomingID))
		return dir
	}
	reserved := func(t *testing.T) string {
		t.Helper()
		return interrupted(t, "link")
	}
	tests := map[string]struct {
		start func(t *testing.T) string
		put   func(path string) error
	}{
		"reserved, other bytes": {reserved, func(path string) error { return os.WriteFile(path, sameSize, privateFile) }},
		"reserved, a directory": {reserved, func(path string) error { return os.Mkdir(path, privateDir) }},
		"deleted, other size":   {deleted, func(path string) error { return os.WriteFile(path, []byte("other"), privateFile) }},
		// A link's size is the length of its target.
		"deleted, a link of its size": {deleted, func(path string) error { return os.Symlink(string(sameSize), path) }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := tt.start(t)
			path := audioPath(dir, incomingID)
			require.NoError(t, tt.put(path))
			before := tree(t, dir)["audio/"+incomingID+".opus"]

			for range 2 {
				a := openArchive(t, dir)
				assert.Equal(t, sizeOf(incomingID), unreclaimed(t, a))
				assert.Equal(t, before, tree(t, dir)["audio/"+incomingID+".opus"])
				closeArchive(t, a)
			}

			require.NoError(t, os.Remove(path))
			closeArchive(t, openArchive(t, dir))
			requireHolds(t, dir, nil, keptID, victimID)
		})
	}
}

func TestAdd_FileAppearsAtItsPath_NeverReplaced(t *testing.T) {
	a, dir := newArchive(t)
	defer closeArchive(t, a)
	a.home.audio.before = func(step string) error {
		if step == "link" {
			return os.WriteFile(audioPath(dir, incomingID), []byte("another file"), privateFile)
		}
		return nil
	}

	err := addIncoming(t.Context(), a, evict(victimID))

	require.ErrorIs(t, err, fs.ErrExist)
	assert.NotErrorIs(t, err, ErrCleanupPending)
	files := tree(t, dir)
	assert.Equal(t, "another file", files["audio/"+incomingID+".opus"])
	assert.Equal(t, string(audioOf[victimID]), files["audio/"+victimID+".opus"])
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
				assert.Empty(t, recovered, "a recovery ran during an addition")
			}
			return nil
		}

		require.NoError(t, addIncoming(t.Context(), a, nil))

		require.NoError(t, <-recovered)
		closeArchive(t, a)
	})
	requireHolds(t, dir, nil, incomingID)
}
