# Design

Challenge every abstraction, dependency and boundary the change adds or
moves. This is a small Go service of flat packages with concrete types; the
common failure is recommending a textbook pattern that adds a layer without
a bug it prevents or a test it enables.

## Shape of the service

- In non-test code, imports run one way: `cmd/llama-swap-voice` wires
  everything; `internal/openai` imports `internal/pipeline` and
  `internal/audio` (for the encoders); `internal/wyoming` imports
  `internal/pipeline` and `internal/audio` (for `WAVHeader`) and never
  `internal/openai`; `internal/pipeline` imports
  `internal/audio` and `internal/upstream` and never `net/http`;
  `internal/audio` imports only `internal/fft`, a leaf that imports the
  standard library alone; `fft`, `upstream` and `voices` import no other
  internal package. Any other reverse or sideways import is a finding.
- `internal/fft` exports `Size`, `ErrLength` and `Correlate`, a stateless
  exact cross-correlator whose error bound `internal/fft/PROOF.md` proves.
- `internal/config` is generic koanf loading (`LoadConfig[T]`); the
  service's own settings, defaults and `Validate` live in
  `cmd/llama-swap-voice/config.go`, and `serverConfig` maps them onto
  `pipeline.Config`.
- `internal/audio` exports a small surface: `NormaliseUpload`, `Limits`,
  `NewEncoder`, `Format`, `NewWAVReader`, `WAVHeader`, `NewStretcher`,
  `MinSpeed`, `MaxSpeed` and three sentinel errors. `decoderPanic` stays unexported
  and reaches `internal/pipeline` through a `Stack()` interface check; that
  is the pattern for extra detail across the boundary.
- cgo is confined to `internal/audio/libopus.go`. Another file importing
  "C", or a C type escaping the `libopus` struct, is a finding.
- The service runs no external programs; non-test code that does needs
  confirmation (AGENTS.md).
- Packages log through the `*slog.Logger` they were constructed with; only
  `main` touches the default logger.
- Closed sets are string types with constants (`audio.Format`,
  `upstream.Backend` with `ParseBackend`); options are functional
  (`upstream.Option`, `WithBackend`).
- `internal/recordings` imports only `internal/audio` and its own
  `recordingid`. `internal/recordings/archive` imports `internal/database`
  and `recordingid`; `internal/database` imports no internal package, and
  no service code imports either yet. `internal/openai`
  imports it for the `/recordings` pages (`WithRecordings`);
  `internal/pipeline` does not, and reaches the store through its own
  `Recorder` interface in `pipeline.Config`. `recordings.Open` takes the
  clock as `now func() time.Time`.
- Tests reach seams through real HTTP (`fakeUpstream`), one package
  variable (`newEncoder`), unexported `wyoming.Server` fields
  (`transcribe`, `idleTimeout`, `writeTimeout`, set through `withServer`),
  unexported `recordings.Store` fields (`ticks`, `write`, `newID`,
  `entryInfo`, `maxBytes`, `maxQueued`), the archive hooks
  `audioDir.before` and `Archive.committed`, `fakeRecorder` behind
  `pipeline.Recorder`, and standard library interfaces (`http.RoundTripper` in
  `roundTripFunc`, `io.WriteCloser` in `panickingEncoder`); no interface
  exists only for tests.

## Lenses, in priority order

1. Design that causes or hides a bug: an invariant enforced in two places
   that can drift (a limit in both `pipeline` and `audio`), a resource whose
   owner is unclear across a package boundary (the TTS slot, the Opus
   encoder handle, the upstream body).
2. Streaming broken by structure: an API that takes `[]byte` where a
   reader or writer keeps replies streaming.
3. Layering: inbound HTTP and its body bounds (`maxSpeechBodyBytes`,
   `uploadMemory`, `http.MaxBytesReader`) belong in `openai`;
   transport-neutral limits (input characters, upload size, decoded
   duration) and audio steps (decoding, time-stretch) in `pipeline`;
   outbound llama-swap HTTP in `upstream`; codecs and DSP in `audio`;
   generic loading in `internal/config`; service defaults and validation in
   `cmd`. In non-test code, HTTP in `audio` or `pipeline`, a
   transport-neutral limit or a decode or stretch step in `openai` handlers,
   or service settings parsed outside `cmd` is a finding.
4. Surface: a new export with no caller outside its package, visibility
   widened without need, a boolean parameter where a named type reads at
   the call site.
5. Premature abstraction: an interface with one implementation added for
   mocking when `fakeUpstream` or a package variable already serves.
6. Naming and organisation.

## Check for what is absent

- A sentinel error exported when a caller in another package needs
  `errors.Is`, as `audio.ErrCorrupt` is for `decodeFailure`.
- A new configuration value threaded through `ServiceConfig`, its owning
  component and `docs/options.md` together; only pipeline settings go through
  `serverConfig` (`main` reads host, port, logging and shutdown itself).
- A named constant for a value from a spec or shared between call sites.

## Finding fields

- Principle: the design principle at stake
- Impact: how this harms correctness, testability or change
- Trade-offs: what the recommended change costs
