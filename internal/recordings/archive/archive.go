// Package archive keeps recordings in one private directory: their metadata
// in recordings.sqlite and their audio in audio/<id>.opus. An interruption at
// any moment leaves each recording either whole or gone.
//
// A row of pending_audio stands for every audio file that no recording refers
// to. It is written before the file can be stranded and cleared after the
// file is durably gone, so recovery deletes only what such a row names. The
// database decides what is live; the files never do.
package archive

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/mniehe/llama-swap-voice/internal/database"
	"github.com/mniehe/llama-swap-voice/internal/recordings/recordingid"
)

// The outcome of a change is in its error. A nil error and ErrCleanupPending
// mean that the change is committed, ErrUncertain that it may be, and any
// other error that it is not.
var (
	ErrInvalidID = errors.New("invalid recording id")
	// ErrIDTaken refuses an id that a recording, a pending row or any file has.
	ErrIDTaken  = errors.New("the recording id is taken")
	ErrNotFound = errors.New("recording not found")
	// ErrCleanupPending marks a committed change that left audio of deleted
	// recordings behind. Recover and the next Open retry the cleanup, and
	// UnreclaimedBytes counts the audio until then.
	ErrCleanupPending = errors.New("the change is committed, but deleted audio remains")
	// ErrUncertain marks a change whose commit failed in a way that hides its
	// outcome. Every file stays, and Recover or the next Open settles it.
	ErrUncertain = errors.New("it is unknown whether the change is committed")
)

// Admission decides on a recording that q's transaction has just inserted. It
// returns the ids of the recordings to delete for it, or an error, which
// undoes the whole addition. It may read and edit metadata through q, but
// must leave every deletion of a recording to the archive, and must not call
// the archive.
type Admission func(ctx context.Context, q *database.Queries) (victims []string, err error)

// Archive is an open archive. It is its directory's only writer, and it runs
// one operation at a time, so that a recovery never meets a change half done.
type Archive struct {
	home *home
	db   *database.DB
	// turn holds one element while an operation runs.
	turn chan struct{}
	// transact is db.WithTx, and a field so that a test can fail a commit.
	transact func(context.Context, func(*database.Queries) error) error
}

// Create starts an archive in dir, which must be empty or missing; its parent
// must exist. An interrupted Create leaves a directory that holds no
// recording and that neither Create nor Open accepts.
func Create(ctx context.Context, dir string) (*Archive, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("create archive: %w", err)
	}

	h, err := createHome(dir)
	if err != nil {
		return nil, fmt.Errorf("create archive: %w", err)
	}

	db, err := database.Open(ctx, h.databasePath())
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create archive: %w", err), h.close())
	}
	return archiveIn(h, db), nil
}

// Open opens the archive in dir and finishes what an interruption left. It
// refuses a directory that lacks its database, that others can access or
// whose files do not match its recordings, and then deletes nothing. Cleanup
// that fails is logged and stays pending.
func Open(ctx context.Context, dir string, log *slog.Logger) (*Archive, error) {
	h, err := openHome(dir)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}

	db, err := database.OpenExisting(ctx, h.databasePath())
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open archive: %w", err), h.close())
	}

	a := archiveIn(h, db)
	pending, err := a.inspect(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open archive: %w", err), a.Close(context.WithoutCancel(ctx)))
	}
	if err := a.reclaim(ctx, pending); err != nil {
		log.Warn("audio without a recording stays in the archive", slog.Any("error", err))
	}
	return a, nil
}

func archiveIn(h *home, db *database.DB) *Archive {
	return &Archive{home: h, db: db, turn: make(chan struct{}, 1), transact: db.WithTx}
}

// begin waits for the archive's turn, which end gives back.
func (a *Archive) begin(ctx context.Context) error {
	select {
	case a.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for the archive: %w", ctx.Err())
	}
}

func (a *Archive) end() { <-a.turn }

// Close waits for the running operation and gives the directory up. When ctx
// ends first, the archive stays open.
func (a *Archive) Close(ctx context.Context) error {
	if err := a.begin(ctx); err != nil {
		return err
	}
	defer a.end()

	return errors.Join(a.db.Close(ctx), a.home.close())
}

// Add stores opus as the audio of rec, whose AudioBytes it sets itself. The
// audio is durable under its final name before the recording exists. admit
// may be nil.
func (a *Archive) Add(ctx context.Context, rec *database.InsertRecordingParams, opus []byte, admit Admission) error {
	if !recordingid.Valid(rec.ID) {
		return fmt.Errorf("add recording %q: %w", rec.ID, ErrInvalidID)
	}

	if err := a.begin(ctx); err != nil {
		return err
	}
	defer a.end()

	live := *rec
	live.AudioBytes = int64(len(opus))
	digest := sha256.Sum256(opus)
	reserved := database.PendingAudio{ID: live.ID, AudioBytes: live.AudioBytes, Sha256: digest[:]}

	if err := a.reserve(ctx, &reserved); err != nil {
		return fmt.Errorf("add recording %s: %w", live.ID, err)
	}

	var deleted []database.PendingAudio
	err := a.home.audio.publish(&reserved, opus)
	if err == nil {
		deleted, err = a.makeLive(ctx, &live, admit)
	}
	if err == nil {
		return a.reclaimDeleted(ctx, deleted)
	}

	err = fmt.Errorf("add recording %s: %w", live.ID, err)
	if errors.Is(err, ErrUncertain) {
		return err
	}
	return errors.Join(err, a.reclaim(ctx, []database.PendingAudio{reserved}))
}

// Delete deletes the recording id and then its audio.
func (a *Archive) Delete(ctx context.Context, id string) error {
	if !recordingid.Valid(id) {
		return fmt.Errorf("delete recording %q: %w", id, ErrInvalidID)
	}

	if err := a.begin(ctx); err != nil {
		return err
	}
	defer a.end()

	var deleted database.PendingAudio
	err := a.commit(ctx, id, rowPending, func(q *database.Queries) (deleteErr error) {
		deleted, deleteErr = deleteRow(ctx, q, id)
		return deleteErr
	})
	if err != nil {
		return fmt.Errorf("delete recording %s: %w", id, err)
	}
	return a.reclaimDeleted(ctx, []database.PendingAudio{deleted})
}

// Recover retries the cleanup that is pending, after the checks that Open
// makes of the recordings.
func (a *Archive) Recover(ctx context.Context) error {
	if err := a.begin(ctx); err != nil {
		return err
	}
	defer a.end()

	pending, err := a.inspect(ctx)
	if err == nil {
		err = a.reclaim(ctx, pending)
	}
	if err != nil {
		return fmt.Errorf("recover archive: %w", err)
	}
	return nil
}

// UnreclaimedBytes returns the size of the audio that no recording refers to
// and that is not deleted yet. An admission reads the same sum from
// SumPendingAudioBytes, in its own transaction.
func (a *Archive) UnreclaimedBytes(ctx context.Context) (size int64, err error) {
	if turnErr := a.begin(ctx); turnErr != nil {
		return 0, turnErr
	}
	defer a.end()

	err = a.transact(ctx, func(q *database.Queries) (sumErr error) {
		size, sumErr = q.SumPendingAudioBytes(ctx)
		return sumErr
	})
	return size, err
}

func (a *Archive) reserve(ctx context.Context, p *database.PendingAudio) error {
	if err := a.home.audio.requireFree(p); err != nil {
		return err
	}

	return a.commit(ctx, p.ID, rowPending, func(q *database.Queries) error {
		added, err := q.ReserveAudio(ctx, database.ReserveAudioParams(*p))
		if err == nil && added == 0 {
			return ErrIDTaken
		}
		return err
	})
}

// makeLive turns a reservation whose audio is published into the recording
// rec, and returns the audio of the recordings that admit deleted for it.
func (a *Archive) makeLive(ctx context.Context, rec *database.InsertRecordingParams, admit Admission) (deleted []database.PendingAudio, err error) {
	err = a.commit(ctx, rec.ID, rowCleared, func(q *database.Queries) error {
		if _, clearErr := q.ClearPendingAudio(ctx, rec.ID); clearErr != nil {
			return clearErr
		}
		if insertErr := q.InsertRecording(ctx, *rec); insertErr != nil {
			return insertErr
		}
		if admit == nil {
			return nil
		}

		victims, admitErr := admit(ctx, q)
		if admitErr != nil {
			return admitErr
		}
		if slices.Contains(victims, rec.ID) {
			return errors.New("the admission deletes the recording it admits")
		}
		for _, id := range victims {
			row, deleteErr := deleteRow(ctx, q, id)
			if deleteErr != nil {
				return fmt.Errorf("make room by deleting %s: %w", id, deleteErr)
			}
			deleted = append(deleted, row)
		}
		return nil
	})
	return deleted, err
}

// deleteRow replaces the recording id by a pending row for its audio.
func deleteRow(ctx context.Context, q *database.Queries, id string) (database.PendingAudio, error) {
	row, err := q.MarkAudioDeleted(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, err
	}

	_, err = q.DeleteRecording(ctx, id)
	return row, err
}

// rowState says what a transaction does to the pending row of an id, which
// tells afterwards whether the transaction was committed.
type rowState int

const (
	rowCleared rowState = iota
	rowPending
)

// commit runs fn in one transaction, which leaves the pending row of id in
// the state want. A commit that reports an error may have landed all the
// same, so commit then asks the database. A nil error means that the
// transaction is committed and durable.
func (a *Archive) commit(ctx context.Context, id string, want rowState, fn func(*database.Queries) error) error {
	finished := false
	err := a.transact(ctx, func(q *database.Queries) error {
		if fnErr := fn(q); fnErr != nil {
			return fnErr
		}
		finished = true
		return nil
	})
	if err == nil || !finished {
		return err
	}

	state, readErr := a.stateOf(context.WithoutCancel(ctx), id)
	if readErr == nil && state != want {
		return err
	}
	if readErr == nil {
		// The error may come from the sync that makes the commit survive a
		// power loss, and the caller deletes files on the strength of it.
		readErr = a.home.dir.Sync()
	}
	if readErr != nil {
		return fmt.Errorf("%w: %w", ErrUncertain, errors.Join(err, readErr))
	}
	return nil
}

func (a *Archive) stateOf(ctx context.Context, id string) (rowState, error) {
	err := a.transact(ctx, func(q *database.Queries) error {
		_, getErr := q.GetPendingAudio(ctx, id)
		return getErr
	})
	if errors.Is(err, sql.ErrNoRows) {
		return rowCleared, nil
	}
	return rowPending, err
}

// inspect returns the pending rows once it has checked that every recording
// has its audio, and that no row names a file outside the archive or one that
// is live.
func (a *Archive) inspect(ctx context.Context) (pending []database.PendingAudio, err error) {
	var live []database.ListRecordingsRow
	err = a.transact(ctx, func(q *database.Queries) (listErr error) {
		if live, listErr = q.ListRecordings(ctx); listErr != nil {
			return listErr
		}
		pending, listErr = q.ListPendingAudio(ctx)
		return listErr
	})
	if err != nil {
		return nil, err
	}

	isLive := make(map[string]bool, len(live))
	for i := range live {
		id := live[i].ID
		if !recordingid.Valid(id) {
			return nil, fmt.Errorf("recording %q: %w", id, ErrInvalidID)
		}
		if err := a.home.audio.checkLive(id, live[i].AudioBytes); err != nil {
			return nil, err
		}
		isLive[id] = true
	}
	for i := range pending {
		id := pending[i].ID
		if !recordingid.Valid(id) {
			return nil, fmt.Errorf("pending audio %q: %w", id, ErrInvalidID)
		}
		if isLive[id] {
			return nil, fmt.Errorf("recording %s has a pending row too", id)
		}
	}
	return pending, nil
}

// reclaimDeleted deletes the audio of recordings whose deletion is committed.
func (a *Archive) reclaimDeleted(ctx context.Context, deleted []database.PendingAudio) error {
	if err := a.reclaim(ctx, deleted); err != nil {
		return fmt.Errorf("%w: %w", ErrCleanupPending, err)
	}
	return nil
}

// reclaim deletes the files of pending rows and then clears the rows. A row
// stays when one of its files cannot be deleted or proved to be the
// archive's. The end of ctx does not stop it, because what it leaves takes up
// space until the next recovery.
func (a *Archive) reclaim(ctx context.Context, pending []database.PendingAudio) error {
	var errs []error
	gone := make([]string, 0, len(pending))
	for i := range pending {
		if err := a.home.audio.remove(&pending[i]); err != nil {
			errs = append(errs, err)
			continue
		}
		gone = append(gone, pending[i].ID)
	}
	if len(gone) == 0 {
		return errors.Join(errs...)
	}

	// A row cleared first would forget a file that a power loss brings back.
	if err := a.home.audio.sync(); err != nil {
		return errors.Join(append(errs, err)...)
	}

	ctx = context.WithoutCancel(ctx)
	clearErr := a.transact(ctx, func(q *database.Queries) error {
		for _, id := range gone {
			if _, err := q.ClearPendingAudio(ctx, id); err != nil {
				return err
			}
		}
		return nil
	})
	return errors.Join(append(errs, clearErr)...)
}
