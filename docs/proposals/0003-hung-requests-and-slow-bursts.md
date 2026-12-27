# Proposal 0003: Write hung requests, and cap slow flushes in a burst

| | |
| --- | --- |
| Status | Implemented in v0.10.0 (`InFlightAfter` and `MaxSlowFlushesPerSecond`) |
| Issues | #166 (hung requests), #139 (slow bursts) |
| Scope | core module only |

## Problem

Two gaps around `SlowAfter`, which go together.

1. **A request that hangs writes nothing.** flightrec checks `SlowAfter` when the response starts and when the scope ends. A request stuck on a lock, a dead connection or a dependency with no timeout gets to neither, so its debug records stay in memory, unseen, until it ends or the process is killed. A hang is exactly when the detail is wanted.
2. **A stall flushes everything at once (#139).** When a dependency stalls for a few seconds, every request in flight crosses `SlowAfter` together and writes its whole buffer as the service tries to recover. Fixing gap 1 makes this worse: the hang check writes all of them mid-stall.

## Goals

- Opt-in for both. With neither option set, behaviour and the per-record path are unchanged.
- A request still running after a threshold has its buffered records written while it runs, and its later records written soon after they are logged.
- A process-wide cap on how many requests per second are flushed only for being slow. Errors, 5xx, panics, explicit `Flush` and remote flushes are never capped.
- Every skipped flush is counted in `Stats` and noted on the request's summary line.

## Non-goals

- Detecting deadlocks or reporting goroutine stacks: `runtime/trace.FlightRecorder` and pprof do that.
- Capping error flushes. An error burst writing everything is the documented contract.
- Sampling or delayed writes (the other options in #139). A rate cap is simpler to reason about and test; sampling can come later behind the same counters.

## Design: `Options.InFlightAfter`

Named for what it does, not `HangAfter`: flightrec cannot tell a hang from a long request.

- **Detection.** One timer per Recorder, held under `listMu` and armed in `ensureLinked` when a scope joins the active list, like the retained-scope sweeper. Every `InFlightAfter/4` (at least 10 ms) it walks the list, collects scopes whose immutable `startTime` is old enough, releases `listMu`, and handles each. The timer is not rearmed once the list is empty. Arming under `listMu` avoids a lost wake-up between a scope starting and the timer stopping.
- **No streaming state.** An earlier draft switched a written scope to write each later record at once. Review found that this reorders records against the batch being written, removes the `MaxPerScope` bound for long jobs, and adds a branch to every log call. Instead the sweep drains the scope and unlinks it; the scope rejoins the list with its next record and is drained again by a later sweep. Later records are written up to `InFlightAfter/4` late, bounded per sweep by `MaxPerScope`, and nothing changes per record.
- **Ordering.** A per-scope `writeMu` (order `writeMu -> s.mu -> listMu`) is held by the sweep for drain and write, and by End when the option is set, so End never overtakes an early batch and returns only after it is written.
- **Which scopes.** Untriggered scopes are triggered with `slow_request` first (observers, hub announcement, flush marker if headers are not sent). Scopes already triggered (an error log, a remote notice) are written with their own reason: a failed request that then hangs is the worst case.
- **Reason `slow_request`, not a new one.** Flush markers and notifier notices accept only built-in reasons; a new one would be rejected by older services during an upgrade. Records written early carry `flightrec.in_flight: true`, and the first write adds a Warn line `request still running` with duration, method and path.
- **Closing line.** A scope written in flight writes `request completed` at End, with status and duration, since a triggered scope otherwise has no summary and a reader could not tell a finished request from one still hung.
- **One sweep at a time.** The timer is rearmed after the writes, so a blocked `Next` delays the next sweep instead of starting goroutines that queue on the scope. A panic in `Next` during a sweep is recovered, as the server would on the request path, and `trigger` runs before `writeMu` so an observer may end the scope from its callback.
- **Truncation.** The first early batch reports `truncated` and `dropped_records`; both are reset so End does not write a false `buffered records dropped` line.
- **Journal.** Under `s.mu`, the scope moves to a new journal ID with a fresh start entry (and its alias); after the batch is written, the old ID gets its end entry. Recovery after a kill then writes only records not yet written, plus the interrupted-request summary. `bufferRecord` returns the ID current under `s.mu`, and `journalRecord` skips the append if the ID has moved since, so a record drained and written between the two is not journaled again. No new entry kind, so older binaries read the file.
- **Trace ID adoption.** If `AdoptGeneratedTraceID` runs after an early write, the old ID is kept as the alias so both halves of the request can be matched.
- **Exempt.** gRPC streams and hijacked HTTP connections. `flightrec.LongRunning(ctx)` exempts a scope from both `InFlightAfter` and `SlowAfter`, for server-sent events and long polls.
- **Bounds.** `InFlightAfter` below `SlowAfter` is raised to `SlowAfter`. Only scopes that buffered a record are on the list; a hang before the first debug record is documented as a gap rather than putting every scope on the list.

## Design: `Options.MaxSlowFlushesPerSecond`

Zero (default) means no cap.

- A token bucket on the recorder: rate N per second, burst N, behind a leaf mutex. It is touched only when a scope is about to be triggered for slowness. A clock that steps back restarts the refill from the new time instead of freezing the bucket.
- **Gated sites:** the `WriteHeader` check, the check at End, and the in-flight sweep. An explicit `Flush(ctx, "slow_request")` is not gated: it is a decision, not a threshold.
- **One critical section:** the token is taken and `triggered` set under `s.mu`, so no token is spent on a scope that ends or fails meanwhile, and no scope takes two.
- **Empty scopes:** with a cap, a scope with nothing buffered at `WriteHeader` is not triggered there (it could log after the headers and flush uncapped); End decides, when the records are known. At End, a scope with nothing buffered takes no token.
- **Refusals:** a refusal at `WriteHeader` is not asked again at `WriteHeader` or End, so a request that finishes slowly during the burst stays skipped and its token count stays bounded. The sweep asks again on every sweep, whichever check refused: a request still running past `InFlightAfter` after the burst is the hang the option exists for, and the bucket still limits how many are written. A refusal by the sweep is also asked again at End.
- **Counting:** a refused scope that ends untriggered gets `flightrec.flush_skipped: "slow_request"` on its summary line and is counted in `Stats.SlowFlushesSkipped` at End. A scope refused once but kept later (an error, a later sweep) is not counted. `LongRunning` scopes are never marked.
- **Not gated:** `otelflightrec`'s `slow_trace` (a submodule, which would need a core API) and `downstream:`/`remote:` flushes, which come from other services' decisions. Documented.

## Hot-path cost

- Neither option set: no change per record or per scope.
- `InFlightAfter` set: an uncontended `writeMu` lock in End, and a list walk every `InFlightAfter/4`, outside any request.
- Cap set: nothing unless a scope is slow.

## Tests

- A scope past `InFlightAfter` is written before it ends, in order, tagged, with one `request still running` line; later records come with later sweeps or at End, never twice; truncation is reported once.
- An already-triggered scope is written with its own reason.
- gRPC stream and `LongRunning` scopes are not written early.
- After an early write and a simulated kill, recovery writes only the later record and the summary.
- Concurrent logging, sweeps and End under `-race`: every record written exactly once, in order. The test fails if End does not take `writeMu`.
- The timer stops when no scope holds records and rearms on the next one.
- Cap: a burst of slow requests flushes N, skips and counts the rest, notes them on summaries; errors in the same burst all flush; a denied hung request is written on a later sweep.
