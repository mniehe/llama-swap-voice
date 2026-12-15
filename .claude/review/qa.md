### Critical risks in this repository

A change that touches one of these needs a test for it, under the base
rule for critical risks:

1. Silent wrong audio: a reply that plays but has the wrong length, gain or
   timing, or an upload decoded to the wrong frames. Frame counts, granule
   and pre-skip, gain and clipping, WSOLA length and resampled length are
   asserted as exact values or decoded with an oracle.
2. Bounds: every client or upstream input is read through a named limit
   (AGENTS.md "Rules"), tested at the limit and one past it;
   `TestNormaliseUpload_OpusAtLimit_Passes` next to `..._OpusOverLimit_TooLong`
   is the shape. Each rejected format or field has a test beside the
   accepted ones.
3. The contract in `docs/api.md`: the status and error text a client sees,
   including 503 busy, 504 on timeout and the 400 wording for undecodable
   audio, which clients retry on.
4. Slots and shutdown: TTS queue order, slot release on every path
   (`TestServer_Limited_StalledBodyReleasesSlot` is the shape), and the
   shutdown steps in `cmd/llama-swap-voice/main_test.go`.
5. The recordings store, `internal/recordings`: what eviction, expiry and
   the size cap delete, that a kept recording survives them, and that the
   `/recordings` routes refuse a host outside the allow list.

### Fakes and seams a test may use

- llama-swap is not this repository's code. Tests fake it over real HTTP:
  `fakeUpstream` behind `newHarness` and `newBackendHarness` in
  `internal/openai/harness_test.go`, `newPipeline` in
  `internal/pipeline/fake_test.go`, and the fake client and upstream in
  `internal/wyoming/harness_test.go`.
- These replacements of the repository's own code are allowed, each to
  force a failure or a moment nothing else reaches:
  - the package variable `newEncoder`, swapped in
    `internal/openai/speech_encoding_test.go`;
  - the unexported `wyoming.Server` fields `transcribe`, `idleTimeout` and
    `writeTimeout`, set through `withServer`;
  - the unexported `recordings.Store` fields `ticks`, `write`, `newID`,
    `entryInfo`, `maxBytes` and `maxQueued`, and the clock passed to
    `recordings.Open`; the store itself is real, in `t.TempDir()`;
  - `fakeRecorder` in `internal/pipeline/recording_test.go`, which stands
    in for the store behind the `pipeline.Recorder` interface;
  - in `python/tests`, `FakeEngine` from `conftest.py` with `monkeypatch`
    on a module constant or function of `qwen_tts_server`.
- A mock of this repository's code that is not on this list is a finding.

### Conventions

- testify `require` and/or `assert` in every Go test file; test names read
  `TestUnit_Condition_Result` (`TestTTSGate_Abandon_HandedSlotPassesOn`).
- HTTP tests assert what upstream received with `lastCall`, `callsTo` and
  `callCount`, and the client's error text with `errorMessage`. Pipeline
  tests assert the error's kind and message with `requireKind`.
- Oracles: `requireTool` in `internal/audio/oracle_test.go` and the helper
  in `internal/openai/speech_encoding_test.go` skip when `opusinfo`,
  `opusdec` or `ffmpeg` is missing. An encoder assertion that only an
  oracle checks passes silently without those tools; say so in the
  Verification hint.
- `opusCreated` and `opusDestroyed` (`libopus.go`) let tests prove every C
  encoder is freed; `encoder_test.go` shows the pattern.
- `tools/test.txt` is `go test ./...`; `tools/race.txt` is
  `go test -race -timeout 30m ./...`, every package; `tools/pytest.txt` is
  the GPU-free Python suite.

### Stricter rules for named paths

- `internal/audio/testdata`: `audio_test.go` pins `fixtureFrames`, and
  `testdata/README.md` records the command that made each clip. A changed
  fixture without a README update and a stated reason is a finding.
- A changed parser has a fuzz target that reaches it: `FuzzNormaliseUpload`
  and `FuzzOpusPacket` (`internal/audio/fuzz_test.go`), `FuzzStretcher`
  (`wsola_test.go`), `FuzzCorrelate` (`internal/fft/fft_test.go`),
  `FuzzReadEvent` (`internal/wyoming/fuzz_test.go`), `FuzzSplitter`
  (`internal/wyoming/sentences_test.go`). No target reaches `NewWAVReader`;
  a change to its header parsing adds one. A deleted seed is a finding.
- A new test that synchronises with `time.Sleep` where a channel, a fake
  clock or `testing/synctest` would work is a weak test.
