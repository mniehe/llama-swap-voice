// Package archive keeps recordings in one private directory: their metadata
// in recordings.sqlite and their audio in audio/<id>.opus. An interruption at
// any moment leaves each recording either whole or gone.
//
// A row of pending_audio stands for every audio file that no recording refers
// to. It is written before the file can be stranded and cleared after the
// file is durably gone. Recovery deletes only what such a row names.
//
// The same content does not make a file the archive's. Each audio file has a
// second hard link, audio/<id>.witness, from before its first byte until it is
// deleted. A name of the audio that is the same file as its witness is the
// archive's own. A pending row records which file that is, and that record is
// committed before the first of the names goes, because afterwards the names
// prove nothing.
//
// The archive relies on being the only writer of its directory. A lock keeps
// a second archive out, and the permissions keep other users out. Nothing
// stops another program of the same user from replacing a file between the
// last check of it and its deletion.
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

// The kinds of a pending row.
const (
	creation = "creation"
	deletion = "deletion"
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
	// ErrUncertain marks a change whose commit failed, which hides whether it
	// took effect. Every file stays, and the archive is suspended.
	ErrUncertain = errors.New("it is unknown whether the change is committed")
	// ErrSuspended refuses an operation after a failed commit, until Recover
	// or a new Open has settled what the database holds.
	ErrSuspended = errors.New("the archive is suspended until it is recovered")
)

// Sizes is what counts toward a quota at one moment. It holds the recording
// that asks for admission as a recording, and not as unreclaimed audio too.
type Sizes struct {
	// Recordings are oldest first.
	Recordings       []database.ListRecordingSizesRow
	ProfileBytes     int64
	UnreclaimedBytes int64
}

// Admission decides whether a new recording may stay. It returns the ids of
// the recordings to delete for it, or an error, which undoes the addition. It
// runs inside the addition's transaction and must not call the archive.
type Admission func(Sizes) (victims []string, err error)

// Archive is an open archive. It runs one operation at a time, so that a
// recovery never meets a change half done.
type Archive struct {
	home *home
	db   *database.DB
	// turn holds one element while an operation runs.
	turn chan struct{}
	// suspended is set when a commit failed. What the database then says may
	// not survive a power loss, so no file is deleted on the strength of it.
	suspended bool
	// committed runs after each commit that succeeded, and an error from it
	// hides that success from the archive. Only tests set it.
	committed func() error
}

// Create starts an archive in dir, which must be empty or missing; its parent
// must exist. An interrupted Create leaves a directory that neither Create nor
// Open accepts.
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
// whose files are not the audio of its recordings, and then deletes nothing.
// It reads every audio file for that. Cleanup that fails is logged and stays
// pending.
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
	pending, err := a.settle(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open archive: %w", err), a.Close(context.WithoutCancel(ctx)))
	}
	if err := a.reclaim(ctx, pending); err != nil {
		log.Warn("audio without a recording stays in the archive", slog.Any("error", err))
	}
	return a, nil
}

func archiveIn(h *home, db *database.DB) *Archive {
	return &Archive{home: h, db: db, turn: make(chan struct{}, 1)}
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

// beginUnsuspended is begin for an operation that relies on the database.
func (a *Archive) beginUnsuspended(ctx context.Context) error {
	if err := a.begin(ctx); err != nil {
		return err
	}
	if a.suspended {
		a.end()
		return ErrSuspended
	}
	return nil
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

// Add stores opus as the audio of rec, whose AudioBytes and AudioSha256 it
// sets itself. The audio is durable under its final name before the recording
// exists. admit may be nil.
func (a *Archive) Add(ctx context.Context, rec *database.InsertRecordingParams, opus []byte, admit Admission) error {
	if !recordingid.Valid(rec.ID) {
		return fmt.Errorf("add recording %q: %w", rec.ID, ErrInvalidID)
	}

	if err := a.beginUnsuspended(ctx); err != nil {
		return err
	}
	defer a.end()

	digest := sha256.Sum256(opus)
	live := *rec
	live.AudioBytes, live.AudioSha256 = int64(len(opus)), digest[:]
	reserved := database.PendingAudio{ID: live.ID, Kind: creation, AudioBytes: live.AudioBytes, Sha256: live.AudioSha256}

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
	return errors.Join(err, a.abandon(ctx, &reserved))
}

// Delete deletes the recording id and then its audio.
func (a *Archive) Delete(ctx context.Context, id string) error {
	if !recordingid.Valid(id) {
		return fmt.Errorf("delete recording %q: %w", id, ErrInvalidID)
	}

	if err := a.beginUnsuspended(ctx); err != nil {
		return err
	}
	defer a.end()

	var deleted database.PendingAudio
	err := a.change(ctx, func(ctx context.Context, q *database.Queries) (deleteErr error) {
		deleted, deleteErr = a.deleteRow(ctx, q, id)
		return deleteErr
	})
	if err != nil {
		return fmt.Errorf("delete recording %s: %w", id, err)
	}
	return a.reclaimDeleted(ctx, []database.PendingAudio{deleted})
}

// Recover retries the cleanup that is pending and ends a suspension. It opens
// the database afresh and makes the checks that Open makes of the recordings.
// When one of them fails, the archive is suspended.
func (a *Archive) Recover(ctx context.Context) error {
	if err := a.begin(ctx); err != nil {
		return err
	}
	defer a.end()

	a.suspended = true
	pending, err := a.reopen(ctx)
	if err == nil {
		err = a.reclaim(ctx, pending)
	}
	if err != nil {
		return fmt.Errorf("recover archive: %w", err)
	}
	return nil
}

// reopen replaces the database connection, so that SQLite undoes an unfinished
// commit from its journal, and settles what the database then holds.
func (a *Archive) reopen(ctx context.Context) ([]database.PendingAudio, error) {
	if err := a.db.Close(ctx); err != nil {
		return nil, err
	}
	db, err := database.OpenExisting(ctx, a.home.databasePath())
	if err != nil {
		return nil, err
	}
	a.db = db
	return a.settle(ctx)
}

// settle checks the archive and returns the pending rows, on which files may
// be deleted from then on. It records the identity of each file that its
// witness still proves.
//
// SQLite commits by deleting its journal and then syncing the directory. When
// that sync failed, or the process died before it, the change is visible and
// a power loss can still undo it. A commit of its own closes that gap: it
// succeeds only when the directory is synced.
func (a *Archive) settle(ctx context.Context) ([]database.PendingAudio, error) {
	pending, err := a.inspect(ctx)
	if err != nil {
		return nil, err
	}
	if len(pending) == 0 && !a.suspended {
		return nil, nil
	}

	err = a.change(ctx, func(ctx context.Context, q *database.Queries) error {
		changed, countErr := q.CountRecovery(ctx)
		if countErr != nil {
			return countErr
		}
		if changed != 1 {
			return fmt.Errorf("the database holds %d rows to count recoveries and needs exactly one", changed)
		}
		return a.identifyRows(ctx, q, pending)
	})
	if err != nil {
		return nil, fmt.Errorf("commit before the cleanup: %w", err)
	}
	a.suspended = false
	return pending, nil
}

// identifyRows records in the pending rows which files their witnesses prove.
// An identity that a row has already stays, because the names that proved it
// may be gone.
func (a *Archive) identifyRows(ctx context.Context, q *database.Queries, pending []database.PendingAudio) error {
	for i := range pending {
		p := &pending[i]
		if p.Identity != "" {
			continue
		}
		identity, err := a.home.audio.identify(p)
		if err != nil {
			return err
		}
		if identity == "" {
			continue
		}
		if err := recordIdentity(ctx, q, p.ID, identity); err != nil {
			return err
		}
		p.Identity = identity
	}
	return nil
}

func recordIdentity(ctx context.Context, q *database.Queries, id, identity string) error {
	changed, err := q.IdentifyPendingAudio(ctx, database.IdentifyPendingAudioParams{ID: id, Identity: identity})
	if err == nil && changed != 1 {
		return fmt.Errorf("no pending row for %s", id)
	}
	return err
}

// UnreclaimedBytes returns the full size of the audio that a pending row
// stands for. A row counts once, from its reservation until its files are
// durably gone, even when only part of the audio or none of it is on the disk.
func (a *Archive) UnreclaimedBytes(ctx context.Context) (size int64, err error) {
	if turnErr := a.beginUnsuspended(ctx); turnErr != nil {
		return 0, turnErr
	}
	defer a.end()

	err = a.db.WithTx(ctx, func(q *database.Queries) (sumErr error) {
		size, sumErr = q.SumPendingAudioBytes(ctx)
		return sumErr
	})
	return size, err
}

func (a *Archive) reserve(ctx context.Context, p *database.PendingAudio) error {
	if err := a.home.audio.requireFree(p); err != nil {
		return err
	}

	return a.change(ctx, func(ctx context.Context, q *database.Queries) error {
		added, err := q.ReserveAudio(ctx, database.ReserveAudioParams{ID: p.ID, AudioBytes: p.AudioBytes, Sha256: p.Sha256})
		if err == nil && added == 0 {
			return ErrIDTaken
		}
		return err
	})
}

// makeLive turns a reservation whose audio is published into the recording
// rec, and returns the audio of the recordings that admit deleted for it.
func (a *Archive) makeLive(ctx context.Context, rec *database.InsertRecordingParams, admit Admission) (deleted []database.PendingAudio, err error) {
	err = a.change(ctx, func(ctx context.Context, q *database.Queries) error {
		if _, clearErr := q.ClearPendingAudio(ctx, rec.ID); clearErr != nil {
			return clearErr
		}
		if insertErr := q.InsertRecording(ctx, *rec); insertErr != nil {
			return insertErr
		}
		if admit == nil {
			return nil
		}

		sizes, sizesErr := sizesIn(ctx, q)
		if sizesErr != nil {
			return sizesErr
		}
		victims, admitErr := admit(sizes)
		if admitErr != nil {
			return admitErr
		}
		if slices.Contains(victims, rec.ID) {
			return errors.New("the admission deletes the recording it admits")
		}
		for _, id := range victims {
			row, deleteErr := a.deleteRow(ctx, q, id)
			if deleteErr != nil {
				return fmt.Errorf("make room by deleting %q: %w", id, deleteErr)
			}
			deleted = append(deleted, row)
		}
		return nil
	})
	return deleted, err
}

func sizesIn(ctx context.Context, q *database.Queries) (sizes Sizes, err error) {
	if sizes.Recordings, err = q.ListRecordingSizes(ctx); err != nil {
		return sizes, err
	}
	if sizes.ProfileBytes, err = q.SumProfileBytes(ctx); err != nil {
		return sizes, err
	}
	sizes.UnreclaimedBytes, err = q.SumPendingAudioBytes(ctx)
	return sizes, err
}

// deleteRow replaces the recording id by a pending row for its audio, which
// records the audio's identity while its names still prove it.
func (a *Archive) deleteRow(ctx context.Context, q *database.Queries, id string) (database.PendingAudio, error) {
	identity, err := a.home.audio.identify(&database.PendingAudio{ID: id, Kind: deletion})
	if err != nil {
		return database.PendingAudio{}, err
	}

	row, err := q.MarkAudioDeleted(ctx, database.MarkAudioDeletedParams{ID: id, Identity: identity})
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	if err != nil {
		return row, err
	}

	_, err = q.DeleteRecording(ctx, id)
	return row, err
}

// change runs fn in one transaction. An error of the commit itself does not
// say whether the transaction took effect, so change then suspends the
// archive and returns ErrUncertain. After any other error nothing changed.
//
// The end of ctx stops the transaction before its commit and never during
// it, or a cancelled request could suspend the archive.
func (a *Archive) change(ctx context.Context, fn func(context.Context, *database.Queries) error) error {
	committing := false
	err := a.db.WithTx(context.WithoutCancel(ctx), func(q *database.Queries) error {
		if fnErr := fn(context.WithoutCancel(ctx), q); fnErr != nil {
			return fnErr
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		committing = true
		return nil
	})
	if err == nil && a.committed != nil {
		err = a.committed()
	}
	if err != nil && committing {
		a.suspended = true
		return fmt.Errorf("%w: %w", ErrUncertain, err)
	}
	return err
}

// inspect returns the pending rows once it has checked that every recording
// has its audio, byte for byte, and that no row names a file outside the
// archive or one that is live.
func (a *Archive) inspect(ctx context.Context) (pending []database.PendingAudio, err error) {
	var live []database.ListRecordingAudioRow
	err = a.db.WithTx(ctx, func(q *database.Queries) (listErr error) {
		if live, listErr = q.ListRecordingAudio(ctx); listErr != nil {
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !recordingid.Valid(live[i].ID) {
			return nil, fmt.Errorf("recording %q: %w", live[i].ID, ErrInvalidID)
		}
		if err := a.home.audio.checkLive(&live[i]); err != nil {
			return nil, fmt.Errorf("recording %s: %w", live[i].ID, err)
		}
		isLive[live[i].ID] = true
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

// abandon deletes what publish made for a recording that was not added.
func (a *Archive) abandon(ctx context.Context, p *database.PendingAudio) error {
	if p.Identity != "" {
		err := a.change(context.WithoutCancel(ctx), func(ctx context.Context, q *database.Queries) error {
			return recordIdentity(ctx, q, p.ID, p.Identity)
		})
		if err != nil {
			// Not wrapped, for the reason that reclaim gives.
			return fmt.Errorf("record the file to delete: %v", err)
		}
	}
	return a.reclaim(ctx, []database.PendingAudio{*p})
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

	clearErr := a.change(context.WithoutCancel(ctx), func(ctx context.Context, q *database.Queries) error {
		for _, id := range gone {
			if _, err := q.ClearPendingAudio(ctx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if clearErr != nil {
		// Not wrapped: ErrUncertain would say that the caller's change is in
		// doubt, and only this cleanup is.
		errs = append(errs, fmt.Errorf("clear the pending rows: %v", clearErr))
	}
	return errors.Join(errs...)
}
