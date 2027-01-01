# Reference

Options, trace ID rules, log attributes, flush reasons and limits. The API itself is documented on [pkg.go.dev](https://pkg.go.dev/github.com/haawklabs/flightrec).

## Choose what is buffered

| Option | Default | Effect |
| --- | --- | --- |
| `PassLeveler` | `slog.LevelWarn` | Records at or above this level inside a scope are written immediately |
| `BufferLeveler` | `slog.LevelDebug` | Records at or above this level, and below `PassLeveler`, are buffered |
| `SlowAfter` | off | Requests that take this long or longer are kept |
| `MaxSlowFlushesPerSecond` | no cap | At most this many requests per second are kept only for being slow (see below) |
| `InFlightAfter` | off | Requests still running after this long have their records written without waiting for the end, so a hang is visible (see below) |
| `FlushOnStatus` | off | Keeps requests when this function selects a response status below 500 (see below) |
| `DisableHealthySummary` | `false` | Turns off the summary line for healthy requests |

Both levels are optional. The [full quickstart](quickstart.md#add-it-to-a-service) shows how to set them explicitly. Outside a scope, records are delegated to `Next.Enabled` and `Next.Handle` unchanged; inside a scope, flushed records bypass `Next`'s level so debug detail for failed requests is never lost (see [Level Filtering](https://pkg.go.dev/github.com/haawklabs/flightrec#hdr-Level_Filtering)).

For a hot path that does not need the caller file and line, use
`rec.LogAttrs(ctx, slog.LevelDebug, "loaded cart", slog.Int("items", 3))`.
It uses the same scope, levels and triggers as a logger built with
`slog.New(rec)`, but omits caller lookup. Keep using the logger when you
need source locations or attributes attached with `logger.With`.

## Requests that hang

Records are normally written when a request ends, so a request that hangs writes nothing. With `InFlightAfter`, a sweep every quarter of that time finds requests that have run that long and writes their buffered records, after one Warn line, `request still running`, with the duration, method and path. Records logged later are written by the next sweeps, and the rest when the request ends, followed by a `request completed` line with its status and duration, so the outcome is not lost. A sweep never overlaps another: if `Next` blocks, the next sweep waits. Records written this way carry `flightrec.in_flight`. A request that was not already kept is kept with reason `slow_request`, the same reason as at its end, so the flush marker and notifier work with older versions.

gRPC streams and hijacked HTTP connections (websockets) are not swept, since staying open is their job. Call `flightrec.LongRunning(ctx)` in handlers for server-sent events or long polls: neither `InFlightAfter` nor `SlowAfter` then applies to the request. A value of `InFlightAfter` below `SlowAfter` is raised to `SlowAfter`. Only requests that buffered a record are found; a hang before the first debug record writes nothing until it ends. After a hard kill with `StartJournal` running, the next start recovers the records that were not yet written, plus the summary line.

With `InFlightAfter` enabled, an HTTP response that uses `io.Copy` before setting a status waits for data before recording an implicit 200. That copy does not use `sendfile`. Explicitly writing the response status before the copy keeps the fast path available.

## Slow bursts

When a dependency stalls, every request in flight turns slow at once, and each writes its whole buffer just as the service tries to recover. `MaxSlowFlushesPerSecond` caps how many requests per second are kept for `slow_request`, by `SlowAfter` or `InFlightAfter`. Requests over the cap are handled as healthy: their buffer is dropped (or retained, with `Retain`), their summary line carries `flightrec.flush_skipped: "slow_request"`, and `Stats.SlowFlushesSkipped` counts them when they end. A request refused when its response starts stays refused for that check and at its end. The in-flight sweep asks again on every sweep, whichever check refused the request, so a request still running past `InFlightAfter` after the burst is written then: a hang is what `InFlightAfter` is for. A request refused by the sweep is also asked again at its end. With the cap set, a request that has buffered nothing when its response starts is decided at its end, since it may log after the headers are sent; such a request sends no flush marker for slowness.

The cap applies only to slowness. A request that logs an error, returns a 5xx or panics is kept as usual, even after its slow flush was refused, and so are `Flush(ctx, reason)` calls and flushes asked for by other services (`downstream:`, `remote:`). `otelflightrec`'s `slow_trace` is not capped.

## Statuses that mean a fault

A status below 500 counts as healthy, but a 404 on a page that should exist, or a 409 on a route that should accept the request, can be your fault rather than the client's. `FlushOnStatus` keeps those requests without a `Flush` call in each handler:

```go
FlushOnStatus: func(meta flightrec.ScopeMeta, status int) bool {
	return status == http.StatusNotFound && strings.HasPrefix(meta.Path, "/products/")
},
```

It can only add requests: a 5xx is kept without calling it, and it does not apply to gRPC. It is called at most once per scope, just before the final response headers, or at `End` for scopes started with `StartScope` (statuses 1 to 499). A request already kept when checked skips it, and so does a handler that panics or hijacks the connection before writing a status. Another trigger can still win before or during the call; the first reason is kept. It runs synchronously and concurrently with other requests, so keep it fast. While it is set, a file copied with `io.Copy` before any `WriteHeader` call is not sent with `sendfile`; `http.ServeContent` and `http.FileServer` are not affected. A panic in it counts as `false` and in `Stats.FlushOnStatusPanics`.

Clients can cause a 404 whenever they like, so match the path or method rather than every 404: each match writes that request's buffer, up to `MaxPerScope`. No cap applies either. If the service itself breaks, say with an empty route table, every matching request is written in full. The function can return `false` once it has kept enough, but flightrec does not count or mark the requests it turns down.

The records carry `http_404`, and a `request completed` line follows them with the status, path and duration, even if the request logged nothing. With `EnableFlushMarker`, the response says `explicit_flush`, a value older versions accept, so a calling service that uses `NewTransport` records `downstream:explicit_flush`.

## Limit memory

| Option | Default | When the limit is reached |
| --- | --- | --- |
| `MaxPerScope` | 256 KB | The request drops its oldest records, and a single record larger than the limit is dropped by itself. Its flushed output is marked `flightrec.truncated` |
| `MaxTotal` | 64 MB | The oldest requests lose their buffers |

When active buffers use at least 75% of `MaxTotal`, new buffers start with
up to six slots instead of 24. They grow on demand. The limits and eviction
order stay the same. `BufferedBytes` counts active buffers. Empty backing
arrays can remain in Go's pool until garbage collection.

A failed request that lost every buffered record writes one `buffered records dropped` line at Warn level, with `flightrec.truncated` and `flightrec.dropped_records`, so the loss is visible in the log and not only in `Stats`.

## Slow log destinations

If a slow writer stalls requests, put [`github.com/haawklabs/flightrec/async`](../async/writer.go) under your
formatter. Only the destination write moves off the request path. Formatting
and redaction still run synchronously. The default recorder is unchanged.

```go
w, err := async.New(os.Stderr, 1024, 4<<20)
if err != nil {
    return err
}
rec := flightrec.New(flightrec.Options{Next: slog.NewJSONHandler(w, nil)})
```

Stop producers, then call `w.Shutdown(ctx)` and check its error before closing
the destination. A timeout cannot interrupt an underlying write. Set a write
deadline on network sinks. Monitor `w.Stats().Dropped` and `Failed` independently
of recorder counters. At capacity the newest write is lost, even for errors.
One trace may be partially delivered. A crash loses pending writes and the
journal can mark a scope complete before the queue drains. Use a synchronous
destination when delivery matters more than latency.

## Trace IDs from requests

The trace ID is taken from the trace already in the request context if there is one (OpenTelemetry middleware or interceptors that run before flightrec, or `Options.TraceExtractor`), so logs, spans and cross-service flush all use the same trace. Either middleware order works with `otelflightrec`: when OpenTelemetry middleware runs inside flightrec's, the server span's trace replaces a generated or header ID as soon as the span starts, and a header ID stays an alias, so services that forwarded it still match the request for cross-service flush. Otherwise it is taken from `traceparent`, then `X-Trace-Id`, then `X-Request-Id`, and finally generated. `traceparent` must be valid as the W3C Trace Context specification defines it (lowercase hex, non-zero IDs). `X-Trace-Id` and `X-Request-Id` values are used only when they are 1 to 128 bytes of letters, digits and `_ . : - / + = @`; otherwise the next source is tried.

A client can choose these headers, so they are used only with `TrustRequestTraceIDs: true`; by default trace IDs come from your own tracing or are generated. Likewise the `Flightrec-Flush` response header is sent only with `EnableFlushMarker: true`. Set both only on services that your own services call.

## Monitor it

`Recorder.Stats()` returns a snapshot you can export to your metrics system.

```go
st := rec.Stats()
slog.Info("flightrec",
	"active_scopes", st.ActiveScopes,
	"buffered_bytes", st.BufferedBytes,
	"scopes_flushed", st.ScopesFlushed,
	"dropped_per_scope_cap", st.RecordsDroppedPerScopeCap,
	"dropped_total_cap", st.RecordsDroppedTotalCap,
)
```

### Prometheus and Grafana

Mount the [metrics example](../examples/prometheus/metrics.go) on a private
mux outside the recorder middleware. Import it as
`"github.com/haawklabs/flightrec/examples/prometheus"`.

```go
metricsMux.Handle("GET /metrics/flightrec", prometheus.Handler(rec))
```

Set the Prometheus scrape job's `metrics_path` to `/metrics/flightrec`.
In Grafana, import [dashboard.json](../examples/prometheus/dashboard.json)
and choose that Prometheus data source. The dashboard separates records
lost to the per-scope and total caps from slow flushes skipped by policy.
Healthy discards do not count as loss. No trace IDs or request paths become
labels.

## What appears in your logs

| Attribute | On | Meaning |
| --- | --- | --- |
| `flightrec.trace_id` | every record in a request | The request's trace ID |
| `flightrec.span_id` | records logged inside an active OpenTelemetry span | The 16-hex-char ID of the span active at log time |
| `flightrec.flush_reason` | flushed records | Why the request was kept (see below) |
| `flightrec.truncated`, `flightrec.dropped_records` | first flushed record if records were lost, or a `buffered records dropped` line if none is left; after a crash, the first recovered record and the summary line | Records are missing: a memory limit was hit, the journal ring overwrote them, or they were too large to journal. `dropped_records` counts them where known |
| `flightrec.recovered`, `flightrec.recovered_host`, `flightrec.recovered_process_start` | records recovered after a crash | Written by the next start of a killed process (`StartJournal`) |
| `flightrec.recovered_scope` | records recovered for a request with no trace ID | Groups the lines of that request |
| `duration`, `status` (or `grpc.code`), `method`, `path`, `flightrec.dropped_records` | the summary line | Outcome of a healthy request |
| `flightrec.dropped_spans` | the exported root span of a healthy trace (`otelflightrec`, `HealthyExportRootOnly`) | Child spans dropped because the trace was healthy |
| `flightrec.request_id` | records and the summary line of a request whose header ID was replaced by its OpenTelemetry span's trace | The request header ID the request arrived with |
| `flightrec.retained_records` | the summary line, with `Retain` | Records kept for a later remote flush instead of being dropped |
| `flightrec.flush_skipped` | the summary line, with `MaxSlowFlushesPerSecond` | The request was slow but not kept, because the cap was reached |
| `flightrec.in_flight` | records written while the request was still running, and the `request still running` line (`InFlightAfter`) | The request had not ended when the record was written |

| Trigger | `flightrec.flush_reason` |
| --- | --- |
| A record at Error level or above was logged | `error_log` |
| Response status 500 or above | `http_500`, `http_502`, `http_503`, `http_504`, `http_5xx` |
| A status below 500 chosen by `FlushOnStatus` | `http_` and the status, such as `http_404` |
| A gRPC server fault (`Unknown`, `DeadlineExceeded`, `Unimplemented`, `Internal`, `Unavailable`, `DataLoss`) or non-gRPC error (client codes like `NotFound`, `InvalidArgument`, `Canceled` do not flush; `DeadlineExceeded` does flush) | `grpc_error` |
| The handler panicked, except `http.ErrAbortHandler` (the panic is re-raised after the flush) | `panic` |
| The request took `SlowAfter` or longer, or was still running after `InFlightAfter` | `slow_request` |
| A span in the trace ended with `codes.Error` or recorded an `"exception"` event, or exceeded `SlowAfter` (`otelflightrec`). A client span whose remote answered with a client error (a gRPC code such as `NotFound`, or an HTTP status below 500) does not trigger: that service decided the request was not a failure | `span_error`, `span_exception`, `slow_trace` |
| The code called `flightrec.Flush(ctx, reason)` or `otelflightrec.FlushTrace(ctx, sp, reason)` | the reason given |
| A service this request called kept its logs (`NewTransport`, gRPC client interceptors) | `downstream:<reason>` |
| Another service, or another scope in this process, kept its logs for the same trace (`StartNotifier`, `Retain`) | `remote:<reason>` |
| The code called `Recorder.FlushTrace(ctx, traceID, reason)` | the reason given |
| The process was killed while the request was in flight, and the next start recovered it (`StartJournal`) | `crash_recovery` |

## Inspect a trace locally

From a Flightrec repository checkout, reconstruct one trace from newline-delimited `slog` JSON.
The error may arrive first, so the command orders events by their original
timestamps. It reads stdin and never contacts a service.

```sh
go install ./cmd/flightrec
flightrec req-1042 < service.jsonl
flightrec -replay req-1042 < service.jsonl > ordered.jsonl
```

Use the canonical `flightrec.trace_id`, not a `flightrec.request_id` alias.
Duplicate trace IDs or timestamps within a record are rejected. Include the Go binary directory in `PATH` or
use `go run ./cmd/flightrec` in place of `flightrec`. The default view shows
elapsed time, level, message and flush reason. Replay writes the full JSON
records with pauses capped at one second per gap. It does not resend requests.
The input needs RFC3339 timestamps on matching records. Ties keep input order.
Limits are 1 MiB per line and 10,000 events or 8 MiB per selected trace.
Treat replay output as sensitive.

## Limits

- **Spans stay in one process.** Cross-service flush keeps logs in other services. `otelflightrec` keeps spans only in the process where the scope was triggered; a service flushed by a remote notice has already exported or dropped its spans.
- **Cross-service flush is best effort.** See [Keep logs across services](cross-service.md).
- **A hard kill needs the journal.** Panics are flushed. After `SIGKILL` or an out-of-memory kill, buffered records are recovered on the next start only with [`StartJournal`](crash-recovery.md), and only those still in its ring.
- **Logs after a request ends are written at once.** A record logged with the request's context after its scope ended (a goroutine using `context.WithoutCancel(r.Context())`, say) is written immediately if it is at or above `BufferLeveler`, even below `PassLeveler`, since there is no buffer left to hold it.
- **The context must be passed.** `slog.Debug(...)` without a context has no request to attach to and is handled as a log outside a request.
- **Values are captured by reference until a request ends.** Attributes implementing `slog.LogValuer` are resolved when buffered. A pointer, map or slice logged with `slog.Any` shows its state when the request ends; with `Retain`, a copy is taken then, which costs time on healthy requests that log many distinct pointers.
