-- ReserveAudio adds no row when a recording or a pending file has the id.
-- name: ReserveAudio :execrows
INSERT INTO pending_audio (id, kind, audio_bytes, sha256)
SELECT sqlc.arg(id), 'creation', sqlc.arg(audio_bytes), sqlc.arg(sha256)
WHERE NOT EXISTS (SELECT 1 FROM recordings WHERE recordings.id = sqlc.arg(id))
ON CONFLICT DO NOTHING;

-- MarkAudioDeleted records that the audio of a recording is to be deleted.
-- The same transaction deletes the recording.
-- name: MarkAudioDeleted :one
INSERT INTO pending_audio (id, kind, audio_bytes, sha256, identity)
SELECT recordings.id, 'deletion', recordings.audio_bytes, recordings.audio_sha256, sqlc.arg(identity)
FROM recordings
WHERE recordings.id = sqlc.arg(id)
RETURNING *;

-- name: IdentifyPendingAudio :execrows
UPDATE pending_audio SET identity = ? WHERE id = ?;

-- name: ListPendingAudio :many
SELECT * FROM pending_audio ORDER BY id;

-- name: ClearPendingAudio :execrows
DELETE FROM pending_audio WHERE id = ?;

-- SumPendingAudioBytes returns what the pending files count toward the
-- dataset quota, beside ListRecordingSizes and SumProfileBytes.
-- name: SumPendingAudioBytes :one
SELECT CAST(coalesce(sum(audio_bytes), 0) AS INTEGER) AS pending_bytes
FROM pending_audio;

-- CountRecovery changes the one row of recoveries.
-- name: CountRecovery :execrows
UPDATE recoveries SET runs = runs + 1;
