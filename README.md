<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/flightrec-dark.svg">
    <img src="docs/media/flightrec.svg" alt="flightrec" width="156">
  </picture>
</h1>

<p align="center"><strong>Debug logs for the requests that fail. One line for the ones that don't.</strong></p>

<p align="center">
  <a href="https://github.com/haawklabs/flightrec/actions/workflows/ci.yml"><img src="https://github.com/haawklabs/flightrec/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://pkg.go.dev/github.com/haawklabs/flightrec"><img src="https://pkg.go.dev/badge/github.com/haawklabs/flightrec.svg" alt="Go Reference"></a>
  <a href="https://github.com/haawklabs/flightrec/releases"><img src="https://img.shields.io/github/v/release/haawklabs/flightrec" alt="Release"></a>
</p>

Wrap your Go `log/slog` handler to buffer debug and info records per request. Warnings and errors go straight to your sink. A failed request also writes its buffered history. Set `SlowAfter` to capture slow requests too. The core uses only the standard library.

## Try it in one command

With Go 1.26 or later, run a checkout simulation without cloning the repo or starting a server.

```sh
go run github.com/haawklabs/flightrec/examples/demo@v0.12.0
```

**20,010 → 1,200 log lines** in the [bundled demo](examples/demo/main.go). That's 94% fewer lines than always-on Debug for 1,000 checkouts, 20 debug calls each and 10 failures. The demo verifies that a failed checkout kept all 20 steps in order and the error. Savings shrink as failures increase.

![A healthy checkout writes one summary. A failed checkout writes its error and the preceding steps. The volume demo compares 20,010 lines with 1,200.](docs/media/checkout.svg)

[Try the offline playground](docs/playground/) · [Read the quickstart](docs/quickstart.md) · [See the measurements](docs/benchmarks.md) · [Ask a question](https://github.com/orgs/haawklabs/discussions)

## Install

Flightrec requires Go 1.26 or later. Run this in the directory containing your project's `go.mod` on macOS, Linux or Windows.

```sh
go get github.com/haawklabs/flightrec
```

**macOS with [Homebrew](https://formulae.brew.sh/formula/go)**

If you don't have Go yet, install it before running `go get`.

```sh
brew install go
```

## Quick start

```go
package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/haawklabs/flightrec"
)

func main() {
	rec := flightrec.New(flightrec.Options{
		Next:          slog.NewJSONHandler(os.Stdout, nil), // your existing handler
		PassLeveler:   slog.LevelWarn,                      // written immediately
		BufferLeveler: slog.LevelDebug,                     // buffered per request
		SlowAfter:     2 * time.Second,                     // slow requests are kept too
	})
	slog.SetDefault(slog.New(rec))

	mux := http.NewServeMux()
	mux.HandleFunc("/checkout", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.DebugContext(ctx, "loaded cart", "items", 3)
		slog.DebugContext(ctx, "reserved inventory", "warehouse", "eu-central-1")
		slog.InfoContext(ctx, "calling payment provider", "provider", "stripe")
		if r.URL.Query().Get("fail") == "1" { // simulate a timeout
			slog.ErrorContext(ctx, "payment provider timed out", "attempt", 3)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	if err := http.ListenAndServe("127.0.0.1:8080", flightrec.HTTPMiddleware(rec)(mux)); err != nil {
		panic(err)
	}
}
```

Wrap the handler you already use, set the logger and wrap your router with the same recorder. Pass the request context to `slog.DebugContext` and other context-aware calls. Calls without the scope bypass the buffer.

## What happens on a 502?

Save the example as `main.go` in your Go module and run `go run main.go`. In another terminal, send one successful checkout and one simulated failure.

```sh
curl -i -X POST http://127.0.0.1:8080/checkout
curl -i -X POST 'http://127.0.0.1:8080/checkout?fail=1'
```

The server writes one summary for the 200. For the 502 it writes the error immediately, then flushes the three earlier records when the handler returns.

```jsonc
// POST /checkout -> 200. Three records were buffered, then discarded.
{"level":"INFO","msg":"request completed","flightrec.trace_id":"req-1041","duration":37660,"flightrec.dropped_records":3,"status":200,"method":"POST","path":"/checkout"}

// POST /checkout -> 502. The error is written at once, followed by everything that led up to it.
{"level":"ERROR","msg":"payment provider timed out","flightrec.trace_id":"req-1042","attempt":3}
{"level":"DEBUG","msg":"loaded cart","flightrec.trace_id":"req-1042","flightrec.flush_reason":"error_log","items":3}
{"level":"DEBUG","msg":"reserved inventory","flightrec.trace_id":"req-1042","flightrec.flush_reason":"error_log","warehouse":"eu-central-1"}
{"level":"INFO","msg":"calling payment provider","flightrec.trace_id":"req-1042","flightrec.flush_reason":"error_log","provider":"stripe"}
```

Trace IDs are shortened and timestamps omitted here. Each buffered record keeps its original timestamp. Your trace IDs and duration will vary.

## How it works

<p align="center"><img src="docs/media/how-it-works.svg" alt="A healthy request's debug lines are buffered and dropped, leaving one summary line; a failed request writes every buffered line in order" width="100%"></p>

1. Middleware opens a scope for each request, keyed by its trace ID.
2. Records below the pass level (Warn by default) are buffered in that scope. Warnings and errors are written immediately, as before.
3. When the request ends, the scope is kept if it logged an error, returned a 5xx, panicked, reached a configured `SlowAfter` threshold, called `flightrec.Flush`, or has a status that `FlushOnStatus` chooses.
4. Otherwise the buffer is discarded and one summary line records the duration, status and how many records were dropped.

A request that hangs never ends, so with `InFlightAfter` set, its records are written while it is still running ([details](docs/reference.md#requests-that-hang)).

flightrec wraps the `slog.Handler` you already use, so existing log calls, formats and backends stay as they are, and the core module has no dependencies. Memory is bounded per request and for the whole process, with a counter for every drop; see [docs/reference.md](docs/reference.md) for options and limits.

## Usage

### Keep a request that returned 200

Call `Flush` to keep the buffer when the scope ends. The reason appears on each flushed record.

```go
if order.Total != charged {
	flightrec.Flush(ctx, "payment mismatch")
}
```

### Background jobs and queue consumers

Logs outside a request go straight to your handler. To buffer a unit of work, open a scope around it.

```go
func processJob(ctx context.Context, rec *flightrec.Recorder, jobID string) (err error) {
	ctx, scope := flightrec.StartScope(ctx, rec, flightrec.ScopeMeta{
		TraceID: jobID,
		Method:  "JOB",
		Path:    "sync-invoices",
	})
	defer func() {
		status := 200
		if err != nil {
			status = 500 // 500 or above keeps the buffer
		}
		scope.End(ctx, status)
	}()

	slog.DebugContext(ctx, "fetched invoice batch", "size", 250)
	return syncInvoices(ctx)
}
```

Run the [standalone worker example](examples/worker) from the repository root:

```bash
go run ./examples/worker
```

Each healthy job prints one JSON summary. The failed job prints its error first, then its buffered debug lines with `flightrec.flush_reason` set to `error_log`. The example ends each scope with status `0` because there is no HTTP response.

### gRPC and OpenTelemetry

[`grpcflightrec`](grpcflightrec) provides server and client interceptors. [`otelflightrec`](otelflightrec) exports a healthy trace's root span only and a failed trace in full, sharing triggers with the logs; against a real OTLP exporter, a healthy trace uses 56% less CPU than exporting every span.

<p align="center"><img src="docs/media/otel.svg" alt="SpanProcessor exports only the root span of a healthy trace and every span of a failed one" width="100%"></p>

### Keep logs across services

<p align="center"><img src="docs/media/cross-service.svg" alt="When inventory fails, the Flightrec-Flush header travels back to orders and gateway, and a Redis or NATS notifier reaches services that already finished" width="100%"></p>

When a request fails deep in a call chain, every service that handled it can keep its logs. A response header carries the failure back to callers, and a notifier (Redis or NATS) reaches services that already answered. Both are off by default; turn them on in services that only your own services call:

```go
rec := flightrec.New(flightrec.Options{Next: handler, Retain: 30 * time.Second, TrustRequestTraceIDs: true, EnableFlushMarker: true})
client := &http.Client{Transport: flightrec.NewTransport(http.DefaultTransport)}
stop := rec.StartNotifier(ctx, notifier, flightrec.WithSigningKey(key))
```

See [docs/cross-service.md](docs/cross-service.md) and [`examples/cross-service`](examples/cross-service).

### Inspect a trace locally

From a checkout, reconstruct one trace from newline-delimited `slog` JSON.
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

### Survive a hard kill

<p align="center"><img src="docs/media/crash-recovery.svg" alt="Buffered records are copied to a memory-mapped journal; after kill -9 the next start recovers the in-flight requests" width="100%"></p>

`SIGKILL`, an out-of-memory kill or an expired grace period kills the requests you most need to see. With a journal, the next start writes their debug logs, tagged `crash_recovery`:

```go
stop, err := rec.StartJournal("/var/run/flightrec/journal") // an emptyDir volume in Kubernetes
```

See [docs/crash-recovery.md](docs/crash-recovery.md) and [`examples/crash-recovery`](examples/crash-recovery).

## Performance

Cost of one request that makes 20 log calls with 3 attributes each, on a GitHub Actions runner:

| Path | Time per log call | Allocations per request |
| --- | ---: | ---: |
| Plain slog, debug logging off | 7 ns | 0 |
| **flightrec, healthy request (buffered, then discarded)** | **411 ns** | **4** |
| Plain slog, debug logging on (JSON to `io.Discard`) | 571 ns | 0 |
| flightrec, failed request (buffered, then written) | 1,072 ns | 4 |

Against always-on debug logging, a healthy request takes about 28% less time in this benchmark and writes one line. The bundled demo writes 92.5% fewer bytes at a 1% failure rate. An [end-to-end test](docs/e2e-report.md) ran three services for 10 minutes at 300 req/s with flat memory. Details, methodology and the tracing numbers: [docs/benchmarks.md](docs/benchmarks.md).

## When to use it

Use it when your service handles requests (HTTP, gRPC, queue jobs) and logs with `slog`, and you either run with debug logging off and miss the detail during incidents, or run with it on and pay mostly for healthy traffic. It is not the right tool when:

- You need every line kept, for audit: log those at or above the pass level, or outside flightrec.
- Your log calls do not pass a `context.Context`: only `slog.DebugContext(ctx, ...)` style calls can be tied to a request.

Other limits are listed in [docs/reference.md](docs/reference.md#limits). Before exposing a service to clients outside your system, read [Running flightrec safely](docs/security.md).

## How it compares

| Tool | What it does well | How flightrec differs |
| --- | --- | --- |
| [slogbox](https://github.com/alexrios/slogbox), [slog-fingerscrossed](https://github.com/hectorj/slog-fingerscrossed) | Small, focused buffering handlers for `slog` | Per-request scopes with trace IDs, two memory caps with drop counters, and triggers for status, panics and slow requests |
| AWS Lambda Powertools | Per-invocation log buffering with flush on error | Runs in any Go HTTP or gRPC server, not only on Lambda |
| OpenTelemetry Collector tail sampling | Trace-aware decisions across services | Drops healthy detail inside the process, before it is serialized or sent |
| `runtime/trace.FlightRecorder` | Low-overhead recording of Go runtime events | Records application logs, not scheduler and GC events |

## Security

[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/haawklabs/flightrec/badge)](https://scorecard.dev/viewer/?uri=github.com/haawklabs/flightrec)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/18010/badge)](https://www.bestpractices.dev/projects/18010)

- **Dependencies:** the core module `github.com/haawklabs/flightrec` uses only the Go standard library; its [go.mod](go.mod) has no `require` lines. Integrations that need a dependency (gRPC, OpenTelemetry, Redis, NATS) are separate modules.
- **Data it touches:** the log records you pass to it, held in memory per request and written to your own `slog.Handler`. With `StartJournal`, buffered records are also written to a journal file created with mode 0600. With `StartNotifier`, trace IDs and flush reasons are sent over the notifier you provide (Redis, NATS or in-memory).
- **Secure defaults:** request headers and gRPC metadata do not choose trace IDs, responses carry no flush marker, and `StartNotifier` refuses to start without `WithSigningKey` (HMAC-SHA256) or an explicit `WithoutSigning()`. See [Running flightrec safely](docs/security.md).
- **Reporting a vulnerability:** use [private vulnerability reporting](https://github.com/haawklabs/flightrec/security/advisories/new). Receipt is acknowledged within 2 working days; see the [security policy](.github/SECURITY.md).
- **Verifying releases:** releases are annotated git tags that are never moved or deleted. `go get` checks every module version against the [Go checksum database](https://sum.golang.org), so a downloaded version matches what every other user gets.
- **CI:** every change runs CodeQL, `govulncheck` on each module, short fuzzing runs of the parsers that read untrusted input, and tests with the race detector; [OpenSSF Scorecard](https://scorecard.dev/viewer/?uri=github.com/haawklabs/flightrec) runs on every push to `main` and weekly.

## Stability

flightrec follows semantic versioning. Before 1.0, a minor release may change the API; such changes are listed first in the [changelog](CHANGELOG.md).

## Documentation

The guides below are also published at [docs.haawklabs.com/flightrec](https://docs.haawklabs.com/flightrec/overview/).

- [API reference](https://pkg.go.dev/github.com/haawklabs/flightrec)
- [Reference: options, trace IDs, log attributes, flush reasons, limits](docs/reference.md)
- [Keep logs across services](docs/cross-service.md) and [Survive a hard kill](docs/crash-recovery.md)
- [Running flightrec safely](docs/security.md): public-facing services, notifier authentication, sensitive data
- [Benchmarks](docs/benchmarks.md), [design](docs/design.md), [troubleshooting](docs/troubleshooting.md)

### Use with coding agents

See the [integration skill](skills/flightrec/SKILL.md) for wiring, troubleshooting and tests, or [llms.txt](llms.txt) for a compact reference. To install the skill with the skills CLI, run `npx skills add haawklabs/flightrec --skill flightrec`.

### Full walkthrough

<p align="center">
  <img src="docs/media/walkthrough.svg" alt="flightrec walkthrough: the problem, how per-request buffering works, cross-service flush, crash recovery and OpenTelemetry spans" width="100%">
  <br>
  <sub>A 106-second walkthrough that loops. Also available as a <a href="https://github.com/haawklabs/flightrec/releases/download/v0.5.0/walkthrough.webm">video file</a>; generated from <a href="docs/media/src">docs/media/src</a>.</sub>
</p>

## Contributing

See [CONTRIBUTING.md](.github/CONTRIBUTING.md). To report a vulnerability, follow the [security policy](.github/SECURITY.md). The project's [governance](GOVERNANCE.md) and [maintainers](MAINTAINERS.md) are documented.

## License

[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

[Apache-2.0](LICENSE) · [Artwork credits](docs/media/CREDITS.md)

<p align="center">
  <a href="https://github.com/haawklabs">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/media/haawklabs-logo-horizontal-reversed.svg">
      <img src="docs/media/haawklabs-logo-horizontal-color.svg" alt="haawklabs" width="160">
    </picture>
  </a>
</p>
