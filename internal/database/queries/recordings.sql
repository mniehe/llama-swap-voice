-- name: InsertRecording :exec
INSERT INTO recordings (
    id, at_seconds, at_nanos, duration_ms, source, transcript,
    validation, correct_text, keep, revision, audio_bytes, audio_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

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

-- ListRecordingAudio returns what identifies the audio file of each recording.
-- name: ListRecordingAudio :many
SELECT id, audio_bytes, audio_sha256 FROM recordings ORDER BY id;

-- ListRecordingSizes returns what each recording counts toward the dataset
-- quota, oldest first. Its metadata is the bytes of each text, 8 for each
-- integer and one for keep, and includes its speaker assignments, which a
-- deletion of the recording takes along. octet_length counts bytes past a
-- NUL, where length stops. The audio stands apart, because SQLite turns an
-- integer addition that overflows into a float.
-- name: ListRecordingSizes :many
SELECT id, keep, audio_bytes,
    CAST(
        octet_length(id) + 8 + 8 + 8 + octet_length(source) + octet_length(transcript)
        + octet_length(validation) + octet_length(correct_text) + 1 + octet_length(revision) + 8
        + (
            SELECT coalesce(sum(octet_length(recording_id) + 8 + octet_length(profile_id)), 0)
            FROM recording_speakers
            WHERE recording_id = recordings.id
        ) AS INTEGER
    ) AS metadata_bytes
FROM recordings
ORDER BY at_seconds, at_nanos, id;
