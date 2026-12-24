-- The time a transcription finished is split into UTC seconds and
-- nanoseconds, because one integer of nanoseconds cannot hold every time.
CREATE TABLE recordings (
    id TEXT NOT NULL PRIMARY KEY,
    at_seconds INTEGER NOT NULL,
    at_nanos INTEGER NOT NULL CHECK (at_nanos BETWEEN 0 AND 999999999),
    duration_ms INTEGER NOT NULL CHECK (duration_ms >= 0),
    source TEXT NOT NULL,
    transcript TEXT NOT NULL,
    validation TEXT NOT NULL CHECK (validation IN ('unverified', 'accepted', 'corrected')),
    -- Empty in a corrected recording means that nobody spoke.
    correct_text TEXT NOT NULL CHECK (validation = 'corrected' OR correct_text = ''),
    keep INTEGER NOT NULL CHECK (keep IN (0, 1)),
    revision TEXT NOT NULL CHECK (revision <> ''),
    audio_bytes INTEGER NOT NULL CHECK (audio_bytes >= 0)
) STRICT;

CREATE INDEX recordings_by_time ON recordings (at_seconds, at_nanos, id);

-- position holds the order in which the profiles were added.
CREATE TABLE profiles (
    position INTEGER NOT NULL PRIMARY KEY,
    id TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL
) STRICT;

-- An assignment lives outside its recording's row, so deleting a profile
-- leaves the row and its revision as they are.
CREATE TABLE recording_speakers (
    recording_id TEXT NOT NULL REFERENCES recordings (id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position >= 0),
    profile_id TEXT NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    PRIMARY KEY (recording_id, position),
    UNIQUE (recording_id, profile_id)
) STRICT;
