-- name: InsertRecording :exec
INSERT INTO recordings (
    id, at_seconds, at_nanos, duration_ms, source, transcript,
    validation, correct_text, keep, revision, audio_bytes
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetRecording :one
SELECT * FROM recordings WHERE id = ?;

-- ListRecordings returns every recording, oldest first, without its texts,
-- which may take a MiB each.
-- name: ListRecordings :many
SELECT id, at_seconds, at_nanos, duration_ms, source, keep, audio_bytes
FROM recordings
ORDER BY at_seconds, at_nanos, id;

-- UpdateReview changes no row when expected_revision is stale.
-- name: UpdateReview :execrows
UPDATE recordings
SET validation = sqlc.arg(validation),
    correct_text = sqlc.arg(correct_text),
    keep = sqlc.arg(keep),
    revision = sqlc.arg(revision)
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision);

-- name: DeleteRecording :execrows
DELETE FROM recordings WHERE id = ?;
