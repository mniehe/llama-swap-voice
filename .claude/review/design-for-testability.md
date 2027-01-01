# Design for testability

Find designs in the change that block a test or cause duplication. Each
lens is a question asked only where its trigger is present in the change,
never a checklist the change must satisfy: a principle with no blocked
test and no duplication is not a finding, and an interface, parameter or
type recommended where no test needs it adds complexity without a gain.
A finding names the test it blocks, by name or by the criterion it would
check, or the duplication it causes with both locations. A test that runs
against a real dependency that is fast, local and deterministic (an
in-memory buffer, a temporary directory, a seed the API accepts) is not
blocked. The smallest seam that unblocks the test is the recommendation: a
value or function parameter before an interface.

## Project shape

Go, and one Python program under `python/`.

- Composition root: `cmd/llama-swap-voice/main.go` builds every concrete
  dependency (`voices.Discover`, `upstream.New`, `pipeline.New`,
  `openai.New`, `recordings.Open`, the Wyoming server) and
  `cmd/llama-swap-voice/config.go` validates the settings. The Python
  root is `python/qwen_tts_server/__main__.py`, which builds `Engine` and
  `Worker`.
- Core, which a test runs with no network, clock or process:
  `internal/audio`, `internal/fft`, the sentence splitter in
  `internal/wyoming`, `python/qwen_tts_server/text.py` and `wav.py`.
- Edges: `internal/openai` (HTTP), `internal/wyoming` (TCP),
  `internal/upstream` (the llama-swap client), `internal/voices` and
  `internal/recordings` (the filesystem), `internal/database` and
  `internal/recordings/archive` (SQLite and the filesystem, not used by
  the service yet), `internal/audio/libopus.go`
  (cgo), `python/qwen_tts_server/engine.py` (the model).
- `internal/pipeline` sits between: it imports `internal/audio` and
  `internal/upstream` and never `net/http`, and reaches the recordings
  store through its own `Recorder` field in `pipeline.Config`.
- Seams that exist, each accepted: llama-swap faked over real HTTP
  (`fakeUpstream` in `internal/openai/harness_test.go`, `newPipeline` in
  `internal/pipeline/fake_test.go`, `internal/wyoming/harness_test.go`);
  the package variable `newEncoder`; unexported `wyoming.Server` fields
  set through `withServer`; `recordings.Open(dir, now, log)` with
  `t.TempDir()` and a fake clock, and the unexported `Store` fields
  `ticks`, `write`, `newID`, `entryInfo`, `maxBytes` and `maxQueued`;
  `database.Open` and `archive.Create` on real files in `t.TempDir()`,
  and the unexported archive hooks `audioDir.before` and
  `Archive.committed`, which stop or fail a change at one named step;
  `Worker(engine, queue_size, exit_hook, fatal_exit_grace)` with
  `FakeEngine` from `python/tests/conftest.py`.
- No interface exists only for tests. An unexported field or a function
  parameter is this repository's seam; recommend an interface only when
  neither unblocks the named test.
- In `python/tests`, `monkeypatch` on a module constant or function of
  `qwen_tts_server` is the accepted fix; no other module mock is.

| Language | Seam usually introduced by | Legitimate without a seam |
|---|---|---|
| Go | a value or `func` parameter (`now time.Time`, `func() time.Time`); an interface declared in the consumer package with only the methods it calls, accepted by the constructor, which returns a concrete type | a concrete type with one implementation passed directly; `io.Writer` or `io.Reader` already being the seam, with `bytes.Buffer` in the test; `t.TempDir()`; `httptest.Server` for an HTTP client; a constructor `NewX(...) (X, error)` over unexported fields enforcing an invariant Go's types cannot express, where the zero value `X{}` is either valid or rejected by the methods that use it |
| Python | a parameter with a default (`now: Callable[[], datetime] = datetime.now`); a `typing.Protocol` declared at the consumer; constructor injection with the concrete object built in the entry point | duck typing, so any object with the called methods is a fake without a declared protocol, unless a type checker runs and the parameter is annotated with the concrete class; `io.StringIO` and pytest's `tmp_path`; a frozen dataclass validating in `__post_init__`, which enforces the invariant once at construction; an `enum.Enum` matched with `typing.assert_never` |

## Lenses, in priority order

1. Core reaching the edge: the core depends on a concrete clock, random
   source, filesystem, network, process or framework type. Trigger: a test
   in the change, or one a stated criterion needs, cannot run without that
   dependency being real.
2. Computation interleaved with I/O. Trigger: a test must stand up I/O to
   check a value that could be computed from inputs alone.
3. Interface shaped by its implementer, or wider than its consumers use.
   Trigger: a second real implementation exists in the tree, or a test
   needs a fake that must implement methods no consumer calls.
4. Implementations of one interface not held to the same contract tests.
   Trigger: the change adds a second implementation.
5. Illegal state representable where the type system could forbid it.
   Trigger: the change adds a validity check that runs after construction.
   A check the type system cannot express, enforced once at construction
   or at the boundary, is the accepted form.
6. Extension by a new branch. Trigger: the change adds a case to a switch
   or if-chain that already dispatches on a type tag, and another dispatch
   on the same tag must change with it. A single dispatch on a closed set
   is not a finding.
7. Leaked implementation detail. Trigger: a public signature in the change
   names a storage, transport or lower-layer type its callers must
   construct.
8. More than one reason to change. Trigger: the change edits one file for
   two unrelated requirements, and a test of one must set up the other.
9. A second composition root. Trigger: in an executable, a new constructor
   builds concrete dependencies outside the entry point or the existing
   root. Libraries are exempt.
10. Shallow module. Trigger: a new function or type that only forwards to
    another, its parameters restated, and whose tests repeat the wrapped
    code's tests.

## Check for what is absent

- Every test the change adds runs without a real clock, network, process
  or framework that the behaviour under test does not need.
- Every test the change skips or leaves unwritten for want of a seam is
  named in a finding.
- Every second implementation the change adds runs the contract tests the
  first one runs.
- Every fake a test in the change implements needs only methods a
  consumer calls.
- Every validity check the change adds runs once, at construction or at
  the boundary, rather than in each consumer.
- Every dispatch on a type tag the change extends is the only one on that
  tag, or every other one changes with it.

## Finding fields

Add to the standard format:

- BLOCKS: the test the design prevents, by name or by the criterion it
  would check, or the duplication it causes with both locations
