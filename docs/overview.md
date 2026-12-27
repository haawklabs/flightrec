# What is flightrec

flightrec is a handler for Go's `log/slog` that works like an aircraft flight recorder. It buffers debug and info logs per request and writes the recent history when a request fails. Set `SlowAfter` to capture slow requests too. A healthy request normally leaves one summary line.

## Run a checkout

With Go 1.26 or later, compare 1,000 synthetic requests against always-on debug logging.

```sh
go run github.com/haawklabs/flightrec/examples/demo@v0.12.0
```

Look for `Failed trace check:   PASS`. The demo checks a failed request's 20 debug steps and error. At 1% failures this workload emits 1,200 lines instead of 20,010. See [the benchmark method](benchmarks.md).

![A healthy request's debug lines are buffered and dropped, leaving one summary line; a failed request writes every buffered line in order](media/how-it-works.svg)

## The problem

Services log everything in case it is needed later, and pay to ship and store it although almost none of it is read. Turning debug logging off saves the money until a request fails, and then the detail that explains the failure was never written. flightrec removes the choice: healthy requests cost one line, failed requests come with their full history.

## How it works

1. Middleware opens a scope for each request, keyed by its trace ID.
2. Records below the pass level (Warn by default) are buffered in that scope. Warnings and errors are written immediately, as before.
3. When the request ends, the scope is kept if it logged an error, returned a 5xx, panicked, reached a configured `SlowAfter` threshold, or called `flightrec.Flush`.
4. Otherwise the buffer is discarded and one summary line records the duration, status and how many records were dropped.

flightrec wraps the `slog.Handler` you already use, so existing log calls, formats and backends stay as they are. The core module uses only the Go standard library. Memory is bounded per request and for the whole process, with a counter for every drop.

## What you get

```jsonc
// POST /checkout -> 200. Three records were buffered, then discarded.
{"level":"INFO","msg":"request completed","flightrec.trace_id":"req-1041","duration":37660,"flightrec.dropped_records":3,"status":200,"method":"POST","path":"/checkout"}

// POST /checkout -> 502. The error is written at once, followed by everything that led up to it.
{"level":"ERROR","msg":"payment provider timed out","flightrec.trace_id":"req-1042","attempt":3}
{"level":"DEBUG","msg":"loaded cart","flightrec.trace_id":"req-1042","flightrec.flush_reason":"error_log","items":3}
{"level":"DEBUG","msg":"reserved inventory","flightrec.trace_id":"req-1042","flightrec.flush_reason":"error_log","warehouse":"eu-central-1"}
{"level":"INFO","msg":"calling payment provider","flightrec.trace_id":"req-1042","flightrec.flush_reason":"error_log","provider":"stripe"}
```

Against always-on debug logging, a healthy request takes about 28% less time and writes one line. See [benchmarks](benchmarks.md) for the method and the full numbers.

## When to use it

Use it when your service handles requests (HTTP, gRPC, queue jobs) and logs with `slog`, and you either run with debug logging off and miss the detail during incidents, or run with it on and pay mostly for healthy traffic. It is not the right tool when:

- You need every line kept, for audit: log those at or above the pass level, or outside flightrec.
- Your log calls do not pass a `context.Context`: only `slog.DebugContext(ctx, ...)` style calls can be tied to a request.

## Modules

| Module | What it adds |
| --- | --- |
| `github.com/haawklabs/flightrec` | The handler, HTTP middleware, scopes, cross-service flush and the crash journal |
| `github.com/haawklabs/flightrec/grpcflightrec` | gRPC server and client interceptors |
| `github.com/haawklabs/flightrec/otelflightrec` | Exports a healthy trace's root span only and a failed trace in full |
| `github.com/haawklabs/flightrec/notifier/redisnotifier`, `.../notifier/natsnotifier` | Redis and NATS notifiers that carry a flush to services that already answered |

## Next steps

- [Quickstart](quickstart.md): add flightrec to a service in three changes.
- [Reference](reference.md): options, trace IDs, log attributes and limits.
- [Running flightrec safely](security.md): read this before exposing a service to clients outside your system.
