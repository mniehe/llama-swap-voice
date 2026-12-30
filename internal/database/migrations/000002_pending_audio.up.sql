-- The digest identifies the audio file of a recording. It is NULL in a row
-- from before this column, whose file nothing can prove to be the right one.
ALTER TABLE recordings ADD COLUMN audio_sha256 BLOB CHECK (length(audio_sha256) = 32);

-- Audio files that no recording refers to: one that is being published
-- (creation), or one whose recording is deleted (deletion). A row is written
-- before its files can be stranded and stays until they are durably gone.
-- audio_bytes is the full size of the audio and counts toward the dataset
-- quota for as long, whatever part of it is on the disk. An id is never here
-- and in recordings at once.
--
-- identity names the one file that the archive wrote, which another file with
-- the same content does not have. It is empty while nothing has proved which
-- file that is, and no file may be deleted for the row until then.
CREATE TABLE pending_audio (
    id TEXT NOT NULL PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('creation', 'deletion')),
    audio_bytes INTEGER NOT NULL CHECK (audio_bytes >= 0),
    sha256 BLOB NOT NULL CHECK (length(sha256) = 32),
    identity TEXT NOT NULL DEFAULT ''
) STRICT;

-- One row that a recovery changes before it deletes a file. The commit of
-- that change makes every commit before it durable too.
CREATE TABLE recoveries (
    runs INTEGER NOT NULL
) STRICT;

INSERT INTO recoveries (runs) VALUES (0);
