-- name: InsertProfile :exec
INSERT INTO profiles (id, name) VALUES (?, ?);

-- ListProfiles returns the profiles in the order they were added.
-- name: ListProfiles :many
SELECT id, name FROM profiles ORDER BY position;

-- name: RenameProfile :execrows
UPDATE profiles SET name = ? WHERE id = ?;

-- DeleteProfile also removes the profile from every recording.
-- name: DeleteProfile :execrows
DELETE FROM profiles WHERE id = ?;

-- name: InsertSpeaker :exec
INSERT INTO recording_speakers (recording_id, position, profile_id) VALUES (?, ?, ?);

-- name: ClearSpeakers :exec
DELETE FROM recording_speakers WHERE recording_id = ?;

-- ListSpeakers returns the speakers of a recording in their assigned order.
-- name: ListSpeakers :many
SELECT profiles.id, profiles.name
FROM recording_speakers
JOIN profiles ON profiles.id = recording_speakers.profile_id
WHERE recording_speakers.recording_id = ?
ORDER BY recording_speakers.position;

-- SumProfileBytes returns what the profiles count toward the dataset quota,
-- by the rule of ListRecordingSizes.
-- name: SumProfileBytes :one
SELECT CAST(coalesce(sum(8 + octet_length(id) + octet_length(name)), 0) AS INTEGER) AS profile_bytes
FROM profiles;
