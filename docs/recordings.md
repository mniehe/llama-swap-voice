# Recordings

With `recordings.enable` on, the service keeps the audio and transcript of
every successful transcription, so that you can listen to them and review
the transcripts. This page describes how the service saves a recording, the
files it writes, reviews and speaker profiles, how long it keeps the files,
and what upgrades and rollbacks do to them.

Related pages: [Recordings](options.md#recordings) in the module options
turns the feature on and limits who can reach it, and
[Recordings](api.md#recordings) in the HTTP API describes the pages, the
forms and their status codes.

## How a recording is saved

The service saves a recording in the background after the transcription
succeeds and it has answered. A failed transcription saves nothing. A save
that fails, for example because the disk is full, is logged as a warning;
the client already has its transcript. Up to 64 MiB may wait to be saved,
counting each recording's audio, its transcript and 512 bytes more; a
recording that would pass that is dropped with a warning. Both warnings
carry the request's `request_id`. On shutdown the service saves what is
waiting until the shutdown budget, `shutdown.total` plus `shutdown.hard`,
has passed, and drops the rest with a warning.

## The files of a recording

Each recording is two files with the same name in the recordings directory:
`<id>.opus`, the audio that was sent to the ASR model as Ogg Opus (16 kHz
mono, 32 kbps, about 14 MB an hour), and `<id>.json`:

```json
{"version":2,"revision":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","at":"2026-11-25T15:30:00.123456789Z","durationMs":2140,"source":"wyoming","transcript":"Turn of the kitten lights.","keep":true,"transcriptionError":true,"correctText":"Turn off the kitchen lights.","profiles":["3f9a1c0b7d2e4a65"],"validation":"corrected"}
```

`source` is `openai` for the HTTP API and `wyoming` for the Wyoming
listener. `at` is the UTC time, to the nanosecond, at which the
transcription finished and the recording was queued, not when it was saved.
The id is that time to the second and a random suffix, such as
`20261125T153000Z-1a2b3c4d`.

The current format has `version` 2 and a randomly generated `revision` that
changes on each metadata write. A restart keeps the revision, so a page
loaded before it still names the current state until the next successful
write. [Upgrades and rollback](#upgrades-and-rollback) describes how the
service reads files in older formats, and how older releases read this one.

## Reviewing a transcript

`validation`, `transcriptionError`, `correctText` and `profiles` hold the
review of the recording. `validation` is `unverified` until someone judges
the transcript, `accepted` when the transcript is what was said, and
`corrected` when it is wrong and `correctText` is what was said.
`transcriptionError` is `true` exactly when `validation` is `corrected`, and
`correctText` is empty unless it is; a file that breaks either rule is not
read. `correctText` is at most 16 KiB, with each line break stored as one
LF. A recording is non-speech, meaning nobody spoke, when its expected text
is empty and validated: `accepted` with an empty `transcript`, or
`corrected` with an empty `correctText`. An empty `transcript` that nobody
has judged stays `unverified`. `profiles` holds the ids of the recording's
[speakers](#speaker-profiles). `transcript` always holds what the
recogniser returned; a review never changes it.

### Revision-checked review edits

A revision-checked review edit, which the service's code offers but the
recordings page does not yet use, carries a verdict, speaker changes or
both, and keeps the recording. It adds a speaker only to a validated
recording that is not non-speech, and it removes a recording's speakers
when it marks the recording as non-speech, only if the edit confirms that.
The existing form keeps its behaviour: it assigns speakers whatever the
validation, a flag sets `corrected`, clearing the flag sets `unverified`,
and it leaves an `accepted` recording accepted.

## Keeping and releasing a recording

In legacy files without a version, a flagged recording is treated as kept
even if `keep` is `false`. From `version` 1 on, `keep` is
independent of the review: a revision-checked release makes a reviewed
recording temporary without dropping its review, including after a
restart, and the recording then expires 7 days after `at`, as if it had
never been kept. The existing unversioned page and forms do not expose that
release: they still keep flagged recordings and refuse a keep-only release
while the flag remains set. Renaming or deleting a profile never changes a
recording's `keep`, `at` or `revision`.

## Speaker profiles

The speaker profiles live in one more file in the recordings directory,
`profiles.json`, which the service writes when you first add a profile:

```json
{"profiles":[{"id":"3f9a1c0b7d2e4a65","name":"Anna"}]}
```

The service picks each id, 16 random hex digits. A recording names its
speakers by id, so a rename shows on every recording at once. Deleting a
profile rewrites only `profiles.json`: a recording that named it no longer
shows it, and drops its id the next time the service writes that
recording's `.json`. `profiles.json` counts toward the
[cap](#retention-and-the-size-cap).

### Mending the profiles file

At start the service refuses to run when `profiles.json` is not a regular
file (a symlink, a directory or a FIFO, which it never opens), is over
32 KiB, is not valid UTF-8, or is not one JSON object whose only key is a
`profiles` list: a missing or `null` list, another key, a profile with a key
besides `id` and `name`, or anything after the object refuses it. It also
refuses a file that breaks a rule the profiles page enforces: more than 64
profiles, an id that is not 16 lowercase hex digits, or a name that is
empty, over 64 bytes, has spaces around it, holds a character that is not
graphic (a control or format character, or a line or paragraph separator),
or that another profile has, ignoring case. `{"profiles":[]}` is valid.
Mend or delete the file to start it again; deleting it removes every
profile from every recording.

## Retention and the size cap

The service deletes recordings that are not kept and are older than 7 days,
once when it starts and then every hour. The two files of all recordings
together may take at most 1 GiB. Before a save that would pass that cap, the
service deletes the oldest recordings that are not kept until the new one
fits. Kept recordings count toward the cap, and so do the recordings left
for you as [unreadable](#unreadable-recordings), any file the service
failed to delete, and `profiles.json`. When those alone leave no room, the
service saves nothing and logs a warning. An edit never deletes a recording
to make room: a review, a keep change, a new profile or a rename that makes
its file larger is refused when the store would then pass the cap, and the
page answers 507. An edit that does not make its file larger, and deleting
a profile, are always allowed. A deletion that fails is logged as a warning
and the service goes on with the others. The retention, the cap and the
interval are fixed.

## Leftover files

The recordings directory must belong to the service alone. At start and
every hour the service deletes, besides expired recordings, the files that
an interrupted save or delete leaves: a `.opus` or `.json` file without its
partner, and its own temporary files, `probe-<digits>.tmp`,
`<id>.opus.<digits>.tmp`, `<id>.json.<digits>.tmp` and
`profiles.json.<digits>.tmp`. It never deletes `profiles.json` and leaves
other files alone.

## Unreadable recordings

At start the service logs one warning for each recording whose `.json` does
not decode, has no `keep` of `true` or `false` or no recording time, is over
7 MiB, or cannot be read once open, and for each recording with a file whose
size it cannot read. The warning names its id and, for a `.json`, the
reason. It leaves both files of such a recording on disk for you to
delete: it does not list, expire or evict it, because it cannot read its
keep mark, but its files count toward the cap. A `.json` the service cannot
open at all, for example because of its permissions, stops the service from
starting.

## Upgrades and rollback

### Upgrading

An older file, with `version` 1 or with neither field, is read without
rewriting it; its next metadata write, of any kind, writes the current
format. Unsupported or malformed versions are left on disk rather than read
as older files.

Older files have no `validation`: a flagged file reads as `corrected` and
any other as `unverified`. A `.json` written before the review fields
existed lacks them and reads as unverified, with no correct text and no
speakers. Speakers that an older release saved on a non-speech recording
stay through every other change, until someone removes them or confirms a
non-speech verdict that clears them.

### Rolling back

Rolling back reads these files in one of two ways. A release that reads
`version` 1 skips each `version` 2 pair as unsupported: it neither lists nor
deletes it, and still counts its bytes toward the cap. Such a pair returns
unchanged when the newer release runs again. A release predating versioned
metadata reads a `version` 2 file as legacy and ignores `validation`; when
it rewrites the file, for a change of its keep mark, it drops `version`,
`revision` and `validation`. An acceptance is then lost, and a corrected
recording is treated as kept again, even if a newer release had released
it. A release older still, without the review fields, also drops
`transcriptionError`, `correctText` and `profiles` on that rewrite, so the
recording keeps only its `keep`. A release before the profiles leaves
`profiles.json` alone and does not count it toward the cap.
