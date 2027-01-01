# Concurrency and cancellation

Find defects on the concurrent paths a change adds or alters: tasks,
shared values, waits, retries and the resources held across them. Every
task the change starts has an owner at path:line that ends it and reads
its result, and a termination path it observes. Cancellation travels
through the mechanism already reaching the code (a context, an
AbortSignal, a CancellationToken, a dropped or aborted JoinHandle,
asyncio.CancelledError) and is never recreated on a path that carries
one. Each value two tasks can reach, one of them writing, has one
synchronisation story: a named lock, a channel that transfers ownership,
an atomic, confinement to one task, or immutability after publication. A
value sent over a channel and never touched again by the sender is
confined, not shared. A Rust type the compiler accepts as Send or Sync is
free of data races unless the change adds `unsafe impl`, `UnsafeCell` or
a raw pointer; a check and an act under separate lock acquisitions or
separate atomic operations is still a defect. Who owns a deadline is
asked here only to find a second party cancelling the same operation or a
task that outlives its owner; whether a timeout is the right failure
belongs to `failure-path-review`. A detector report, quoted, is evidence;
a clean detector run never clears a path the run did not execute.

## Project shape

Go, and one Python program under `python/`. Open these together:

- `cmd/llama-swap-voice/main.go`: `serveOn` owns every long-lived task.
  Shutdown has three steps: `SetShuttingDown` and a `Grace` sleep; `drain`
  (`httpServer.Shutdown` bounded by `Total`); on timeout `cancelRequests`
  cancels the `BaseContext`, `httpServer.Close`, then `awaitHandlers` runs
  `pipeline.Drain` bounded by `Hard`. Request contexts descend from that
  `BaseContext`, not from the signal context.
- `internal/pipeline/admission.go`: `enter` calls `active.Add` under the
  lock `close` sets `closed` with; an `Add` outside it races `Wait`.
- `internal/pipeline/ttsgate.go`: a FIFO of TTS slots. `acquire` takes a
  free slot only when `waiters` is empty; `release` and `abandon` call
  `handOver`. Each slot is released once: `synthesize`
  (`internal/pipeline/speech.go`) on upstream error, else `gatedBody`
  through `once` on EOF or `Close`.
- `internal/wyoming/server.go`: `Serve` starts one goroutine per connection
  and counts it, and itself, in `goroutines`; `Shutdown` and `Close` wait on
  that group. `mu` guards the listener and connection sets.
- `internal/recordings`: one goroutine, `Store.Run(ctx, drain)`, started by
  `startRecordings` in `main.go` and stopped by the function it returns,
  which cancels `ctx`, waits until `recordingsDeadline`, then ends `drain`.
  `mu` guards the index (`byID`, `order`, `skipped`, `stray`, `profiles`)
  and is held across disk writes; `queueMu` guards `queue` and
  `queuedBytes`. No path holds both. `Record` takes `queueMu` alone and
  drops the item when the queue is over `maxQueued`, so a transcription
  never waits on the disk.
- `internal/database/open.go` and `internal/recordings/archive`, which the
  service does not use yet: `DB` has one connection, and `turn` lets one
  transaction run at a time; `Close` refuses those that wait and waits
  for the running one or for its own context. `Archive.turn` runs one
  operation at a time, and `lockHome` refuses a second archive on the
  directory. Another program that writes the archive's files is outside
  its contract (`README.md` "Recording archive").
- `internal/upstream/upstream.go`: `Synthesize` retries once, only when
  `retryable`, with a body built once; `Transcribe` does not retry.
- `python/qwen_tts_server/worker.py`: `Worker` owns the one CUDA thread,
  `tts-worker`, fed by the bounded `jobs` queue. `app.py` runs on asyncio:
  it answers `queue.Full` at once, reads `job.out` through
  `asyncio.to_thread`, and sets `job.cancel` when the client leaves. A
  fatal CUDA error ends the process through `exit_hook`.

Detector: `tools/race.txt` holds `go test -race -timeout 30m ./...` for
every package. `tools/vet.txt` holds `go vet ./...`. Tests in
`internal/wyoming` and `cmd/llama-swap-voice` use `testing/synctest`. The
Python suite (`tools/pytest.txt`) runs no detector.

| Toolchain | Detector and invocation | A report establishes | A clean run does not establish |
|---|---|---|---|
| Go | `go test -race -count=1 ./pkg/...`, inside `nix develop`, which provides cgo's C compiler | two goroutines accessed the same memory, one writing, with no happens-before edge, on an executed path | the absence of races on unexecuted paths; deadlocks, leaks, logic races such as check-then-act under two critical sections |
| Go | `go vet ./...`, whose `lostcancel` and `copylocks` analysers run by default | a cancel function not called on some path; a lock passed or copied by value | that a cancellation reaches the goroutine that should observe it |
| Go | `testing/synctest` (`synctest.Test`) where the test already uses it | the bubble's goroutines deadlocked, which includes one that never exits; fake time removes timing flakes | anything about a goroutine blocked on network I/O or a syscall, which is not durably blocked |
| Python, threads | `faulthandler.dump_traceback_later(timeout, exit=True)` in the test | every thread's traceback at the moment of a hang, even while deadlocked | why the threads waited, or that a run without a hang has no deadlock |

## Lenses, in priority order

1. Unowned or unterminated task: a goroutine, thread or async task whose
   handle is dropped, whose loop waits on a channel or queue nothing
   closes on shutdown, or whose owner returns before joining it.
2. Recreated cancellation: `context.Background()`, a new AbortController
   or a fresh token on a path that already carries one, so the caller's
   cancellation never reaches the work. Deliberate, documented detachment
   with its own bound, such as `context.WithoutCancel` for cleanup with
   its own timeout, is the exception.
3. Shared value with no single story: an access outside the lock that
   guards the others, a mix of atomic and plain access, a lock copied by
   value, a check and an act under separate critical sections.
4. Duplicated effect: a retry, hedge or resubmission after an ambiguous
   outcome (a timeout after send, a lost response, a cancellation
   mid-request) over a non-idempotent operation with no idempotency key
   or deduplication.
5. Resource held past failure or cancellation: a lock, permit,
   connection, file or timer released on success but not on an error
   exit, a future dropped at an await, a caught CancelledError, or a
   goroutine returning on `ctx.Done()`.
6. Blocking on the executor: synchronous I/O, a thread sleep, a contended
   non-async lock or heavy computation inside an async function on a
   tokio worker, the Node event loop or an asyncio loop.
7. Two deadline owners: an inner timeout or cancellation that ends work
   its caller still waits on, or an outer one that leaves the inner task
   running after its owner has returned.

## Check for what is absent

- Every task the change starts has an owner at path:line that joins,
  awaits or aborts it before returning, and a termination path reachable
  on shutdown; every blocking wait in it observes the cancellation in
  scope.
- Every shared value the change adds or touches has its synchronisation
  story stated at path:line, and every access follows it.
- Every retry after an ambiguous outcome is over an idempotent or
  deduplicated operation.
- Every resource acquired on a concurrent path is released on success,
  failure and cancellation.
- Every blocking call inside an async function is moved off the executor.
- When the repository's checks include a detector (`go test -race`, a
  ThreadSanitizer build, loom tests, asyncio debug mode), its output for
  the changed packages is quoted, with the paths it did not execute.

## Finding fields

Add to the standard format:

- OBSERVED: the observable outcome quoted from the line that states it (a
  duplicated write, a task or goroutine count, a hung shutdown, a
  detector report), or "traced, not observed" with the line the trace
  ends at when no line states it
