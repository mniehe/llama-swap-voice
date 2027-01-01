# Correctness

Find changes that are wrong: logic errors, races, broken invariants of a
streaming audio proxy, and discipline violations AGENTS.md forbids. The bugs
worth finding sit between a handler, its middleware and the upstream body it
streams, so trace across files rather than reading hunks alone.

## Project shape

- `cmd/llama-swap-voice/main.go` wires `voices.Discover`, `upstream.New`,
  `pipeline.New` and `openai.New`, then runs `serve` and `shutdown`;
  `config.go` holds `ServiceConfig`, `Validate` and `serverConfig`, which
  builds the `pipeline.Config`.
- `internal/openai/server.go` `Handler` composes
  `logged(recovered(bounded(admitted(mux))))`. `limited` wraps the two audio
  routes: it takes `pipeline.RequestDeadline`, sets the connection deadlines
  (write deadline `responseWriteSlack` later so a 504 still reaches the
  client) before it calls `pipeline.Admit`, which takes a non-blocking slot
  from `ttsSlots` (speech) or `slots` (transcriptions) and applies the
  deadline. `failure` in `failure.go` maps each `pipeline.Kind` to a status.
- `internal/pipeline` holds every step that does not depend on HTTP:
  admission, the TTS queue, `PrepareSpeech`, `Speak`, `Transcribe`, and the
  typed `*pipeline.Error` its callers map to their protocol.
- `internal/audio` decodes uploads into a `normaliser` and encodes replies
  through `NewEncoder`; `libopus.go` is the only cgo file.
- `internal/upstream/upstream.go` talks to llama-swap; `Synthesize` retries once.
- `internal/recordings` keeps each successful transcription as `<id>.opus`
  beside `<id>.json` in one directory, with `profiles.json`.
  `pipeline.Transcribe` hands the audio to `Store.Record` through
  `pipeline.Config.Recorder`; `Store.Run` saves it. `writeAtomic` writes
  through a temporary file and a rename, the `.opus` before the `.json`.
  Three rules delete: `Collect` removes an unkept recording older than
  `Retention`; `makeRoom` evicts the oldest unkept recordings to hold
  `maxBytes`, and returns `ErrFull` rather than delete a kept one; `sweep`
  removes temporary files and half pairs. A recording flagged
  `TranscriptionError` counts as kept. `load` leaves a recording whose
  metadata is unusable on disk, counted in `skipped`.
  `internal/openai/recordings.go` serves the pages.
- `internal/recordings/archive` and `internal/database` are the SQLite
  archive. No service code imports them yet, so the JSON store above is
  what runs. `database.Open` applies the numbered files in
  `internal/database/migrations` and refuses, unchanged, a database it
  cannot trust. `db.go`, `models.go` and `*.sql.go` are sqlc output that
  review excludes: read `internal/database/queries` and the migrations.
  `Archive.Add` commits a `pending_audio` row before it writes the audio,
  and one transaction (`makeLive`) clears that row and inserts the
  recording, whose audio stays. `Delete`, an eviction and a failed `Add`
  leave a row for the audio they remove, and `reclaim` clears it after
  the file is gone. A failed commit suspends the archive until `Recover`.
  `planAdmission` and `checkEdit` in `internal/recordings/quota.go` apply
  `maxStoreBytes`. The archive is the only writer of its directory
  (`README.md` "Recording archive").
- `docs/api.md` is the contract for endpoints, status codes and limits, and
  `docs/options.md` for environment variables and module options;
  `README.md` repeats some values.

## Concurrency: open these together

- `internal/pipeline/admission.go`: `enter` calls `active.Add` under the same
  lock `close` sets `closed` with, so no handler starts once `Drain` waits.
  An `Add` outside that lock races `Wait`.
- `internal/pipeline/ttsgate.go`: FIFO. `acquire` takes a free slot only when
  `waiters` is empty; `release` and `abandon` call `handOver`, which closes
  the oldest waiter's channel instead of incrementing `free`. A waiter whose
  context ends after it was handed the slot is gone from `waiters` and must
  pass the slot on. Every acquired slot is released once: `synthesize` in
  `internal/pipeline/speech.go` releases on upstream error, otherwise
  `gatedBody` releases through `once` on EOF or `Close`; `Speak` closes the
  body on every failure, and `handleSpeech` closes `Speech.PCM` on every
  path after success through `closeSpeech`.
- `internal/openai/recovery.go`: `http.ErrAbortHandler` is re-panicked; once
  `committed` (`trackingWriter.wroteHeader`, `requestlog.go`) a recovered
  panic becomes `ErrAbortHandler`, never a JSON body appended to audio.
- `internal/recordings`: `Store.Run` is the one goroutine; `startRecordings`
  in `cmd/llama-swap-voice/main.go` starts it and its stop function ends
  it. `mu` guards the index and is held across disk writes, `queueMu`
  guards the save queue, and no path holds both. `Record` never waits on
  the disk: it drops the item when the queue is full.
- `cmd/llama-swap-voice/main.go` shutdown, three steps: `SetShuttingDown`
  and a `Grace` sleep; `drain` (`httpServer.Shutdown` bounded by `Total`);
  on timeout `cancelRequests` cancels the `BaseContext`, `httpServer.Close`,
  then `awaitHandlers` runs `pipeline.Drain` bounded by `Hard`. Request
  contexts descend from that `BaseContext`, not from the signal context.

## Lenses, in priority order

1. Discipline, from AGENTS.md: a panic outside tests other than the
   `http.ErrAbortHandler` re-panics in `failure.go` and `recovery.go`;
   `os.Exit` outside `main`; `slog.Default` or `slog.SetDefault` outside
   `main`; an error wrapped without `%w`; `_ = fallible()`; a `//nolint`
   without the linter name and reason; a spec value or repeated value that
   is not a named constant; non-test code importing `os/exec`.
2. Concurrency: the invariants above; a lock held across a blocking channel
   send or receive, or I/O (`handOver` closing a waiter's channel under the
   lock is non-blocking and correct, and `recordings.Store` holds `mu`
   across disk writes by design); a goroutine with no owner that ends it
   (non-test code starts them in `main.go`, `admission.close`,
   `wyoming/server.go` and, through `startRecordings`, `Store.Run`).
3. Streaming: replies encode and write as audio arrives (`streamEncoded`,
   `flushWriter`); buffering a whole reply is a finding. The line is
   response commitment (`committed`): Opus construction writes the Ogg
   headers and can commit the 200 before `newEncoder` returns. A failure
   before commitment is JSON; after it, `streamFailure` (`encoderFailure`).
4. Audio arithmetic: sample, frame and byte conversions (`pcmSampleBytes`,
   `opusFrameSamples`, `opusGranuleScale`, pre-skip), resampler positions,
   WSOLA `expected` and `trim`. A narrowing conversion is bounded first.
   Tests pin exact WAV and Opus fixture frames, allow `mp3PaddingLimit` for
   MP3, and expect the M4A fixture to be rejected.
5. Release: `libopus.destroy` on every path (`newOpusEncoder` `handedOver`,
   `opusEncoder.Close`); `streamEncoded` closes the encoder after a failed
   write; `removeUploads` after `ParseMultipartForm`; the slot release
   `pipeline.Admit` returns, deferred in `limited`.
6. Contracts: an endpoint, status, limit or environment variable changed
   without the page that documents it (`docs/api.md`, `docs/options.md`,
   `docs/qwen-tts-server.md`); an error body not written through `writeError` in
   `respond.go`, except the readiness probe's plain-text 503 while shutting
   down (`writeText`) and a failure after commitment, which aborts.

## Check for what is absent

- Every successful `ttsGate.acquire` meets exactly one release on every
  path: upstream error, body never read. A failed acquire holds no slot.
- Every new `ServiceConfig` field is validated and reaches the component
  that owns it; only pipeline settings go through `serverConfig`.
- Every new third-party call that parses untrusted compressed data sits
  inside `guarded` in `audio.go`; setup from validated values and plain
  accessors (`opus.NewDecoderWithOutput`, `SampleRate`) need not.
- A value added to `audio.Format`, `upstream.Backend`, `outputFormats` or
  `transcriptFormats` is handled at every site that branches on the set.

## Finding fields

- Lens: Discipline / Concurrency / Streaming / Arithmetic / Release / Contracts
