-- Audio files that no recording refers to: one that is being published, or
-- one whose recording is deleted. A row is written before its files can be
-- stranded and stays until they are gone, so audio_bytes counts toward the
-- dataset quota for as long. An id is never here and in recordings at once.
CREATE TABLE pending_audio (
    id TEXT NOT NULL PRIMARY KEY,
    audio_bytes INTEGER NOT NULL CHECK (audio_bytes >= 0),
    -- The digest of the audio that is being published, which tells its files
    -- from any other. NULL when the audio belonged to a deleted recording.
    sha256 BLOB CHECK (length(sha256) = 32)
) STRICT;
