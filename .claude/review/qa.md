### Invariants

A breach of one of these does serious harm, so each is a promise whether
or not the task repeats it. The base rule still decides the test: a
change needs one only for a plausible regression that no existing test
fails for.

1. Silent wrong audio: a reply plays with the right length, gain and
   timing, and an upload decodes to the right frames. Frame counts,
   granule and pre-skip, gain and clipping, WSOLA length and resampled
   length are asserted as exact values or decoded with an oracle.
2. Bounds: every client or upstream input is accepted at its named limit
   and refused one past it (AGENTS.md "Rules");
   `TestNormaliseUpload_OpusAtLimit_Passes` next to `..._OpusOverLimit_TooLong`
   is the shape. Each rejected format or field is refused.
3. The contract in `docs/api.md`: the status and error text a client sees,
   including 503 busy, 504 on timeout and the 400 wording for undecodable
   audio, which clients retry on.
4. Slots and shutdown: TTS queue order, slot release on every path
   (`TestServer_Limited_StalledBodyReleasesSlot` is the shape), and the
   shutdown steps in `cmd/llama-swap-voice/main_test.go`.
5. The recordings store the service runs, the JSON store in
   `internal/recordings`: eviction, expiry and the size cap delete only
   what their rules name, a kept recording survives them, and the
   `/recordings` routes refuse a host outside the allow list.
6. The SQLite archive, `internal/recordings/archive` with
   `internal/database`, which the service does not use yet: a change
   that is interrupted, or whose step fails, leaves each recording whole
   or gone, and recovery deletes only what a pending row names; a
   database upgrade keeps the rows it found; admission holds the dataset
   to `maxStoreBytes` and never picks a kept recording
   (`internal/recordings/quota.go`).

### Decisions and declarations

Test what this repository's code decides: give it an input or a state
and assert the result a caller observes. Review what it declares: a
constant's value, a default, a module option, a column or index in a
migration, a sqlc override, a documented figure. A wrong declaration gets
a corrected value and no test. So a test fills a real database and shows
admission accepting a dataset exactly at the cap and, one byte past it,
naming the victims, or refusing with `ErrFull` when the temporary
recordings cannot make enough room. The value of `maxStoreBytes` is
reviewed.

A tested scenario is one the recorded contract supports. `README.md`
"Recording archive" promises that a crash, a power loss or a failed step
between the archive's own steps leaves each recording whole or gone, so
that is tested. It excludes another program of the same user that writes
the archive's files while it runs: that gives no missing finding and no
lasting test. Name it for the owner, as the base says of an expectation
that nothing records.

### Fakes and seams a test may use

This list records the seams that exist. It allows no new one.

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
  - the unexported hooks `audioDir.before` and `Archive.committed` in
    `internal/recordings/archive`, which stop or fail a change at one
    named step; the archive, its database and its files are real;
  - in `python/tests`, `FakeEngine` from `conftest.py` with `monkeypatch`
    on a module constant or function of `qwen_tts_server`.
- SQLite is never faked. Tests run the real migrations and queries on a
  file in `t.TempDir()` (`newDB`, `newArchive`, `openQuotaDB`), and make
  SQLite fail with real SQL or a damaged file (`breakCommit`, `alter`,
  `damageRecordingsPage`).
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
