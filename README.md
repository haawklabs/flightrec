<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/media/flightrec-dark.svg">
    <img src="docs/media/flightrec.svg" alt="flightrec" width="156">
  </picture>
</h1>

<p align="center"><strong>Keep the debug logs that explain a failed request.</strong></p>

<p align="center">
  <a href="https://github.com/haawklabs/flightrec/actions/workflows/ci.yml"><img src="https://github.com/haawklabs/flightrec/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://pkg.go.dev/github.com/haawklabs/flightrec"><img src="https://pkg.go.dev/badge/github.com/haawklabs/flightrec.svg" alt="Go Reference"></a>
  <a href="https://github.com/haawklabs/flightrec/releases"><img src="https://img.shields.io/github/v/release/haawklabs/flightrec" alt="Release"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/haawklabs/flightrec"><img src="https://api.scorecard.dev/projects/github.com/haawklabs/flightrec/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://www.bestpractices.dev/projects/18010"><img src="https://www.bestpractices.dev/projects/18010/badge" alt="OpenSSF Best Practices"></a>
</p>

Flightrec buffers Go `log/slog` records per request. When a checkout fails, you see the debug steps that led to the error. A healthy checkout normally leaves one summary line. The core uses only the Go standard library.

[Quickstart](docs/quickstart.md) · [API reference](https://pkg.go.dev/github.com/haawklabs/flightrec) · [Documentation](https://docs.haawklabs.com/flightrec/overview/) · [Discussions](https://github.com/orgs/haawklabs/discussions)

## Try it in one command

With Go 1.26 or later, run the checkout demo without cloning the repo or starting a server.

```sh
go run github.com/haawklabs/flightrec/examples/demo@v0.12.0
```

The demo runs 1,000 checkouts with 20 debug calls each and 10 failures. It writes **1,200 lines instead of 20,010** and verifies that a failed checkout kept all 20 steps in order. [Change the failure rate in the offline playground](docs/playground/).

![A successful checkout writes one summary. A failed checkout writes the error followed by its buffered history.](docs/media/checkout.svg)

## Install

In your Go module, run the same command on macOS, Linux or Windows.

```sh
go get github.com/haawklabs/flightrec
```

On macOS, if you need Go first, run [`brew install go`](https://formulae.brew.sh/formula/go).

## Quick start

At startup, wrap your existing `slog.Handler` and HTTP router with the same recorder. Pass the returned handler to your server.

```go
func withFlightrec(mux http.Handler, handler slog.Handler) http.Handler {
	rec := flightrec.New(flightrec.Options{Next: handler})
	slog.SetDefault(slog.New(rec))
	return flightrec.HTTPMiddleware(rec)(mux)
}
```

Pass the request context when logging inside a handler.

```go
slog.DebugContext(r.Context(), "loaded cart", "items", 3)
```

- **Healthy request** — Flightrec discards buffered Debug and Info records and writes a summary.
- **Error, panic or HTTP 5xx** — Flightrec writes the buffered history when the request ends. Warnings and errors pass through immediately.
- **Slow request** — Set `SlowAfter` to keep its history too.

[Run the complete HTTP example](docs/quickstart.md#add-it-to-a-service) to compare a 200 with a 502.

## Inspect a trace locally

Use a `flightrec.trace_id` from newline-delimited JSON logs with RFC3339 timestamps.

```sh
go run github.com/haawklabs/flightrec/cmd/flightrec@latest req-1042 < service.jsonl
```

Add `-replay` before the ID to emit the original JSON in timestamp order. The command reads stdin locally and never resends requests. [Input limits and replay behavior](docs/reference.md#inspect-a-trace-locally).

## Performance

In a [20-call benchmark](docs/benchmarks.md), the median time per log call for a healthy request was 411 ns with Flightrec and 571 ns with always-on JSON debug logging. With Debug disabled, plain slog took 7 ns per call. Savings shrink as more requests fail.

## Production use

Buffering is bounded. Older records can be evicted under pressure. Keep audit logs on a reliable path and redact sensitive values before buffering. Read the [limits](docs/reference.md#limit-memory) and [security guide](docs/security.md) before deployment.

| Task | Guide |
| --- | --- |
| Keep a request that returned 200 | [Explicit flush](docs/quickstart.md#keep-requests-that-succeed-but-are-wrong) |
| Capture a hanging request or handle a slow sink | [In-flight writes](docs/reference.md#requests-that-hang) · [Async output](docs/reference.md#slow-log-destinations) |
| Record work outside HTTP | [Background jobs](examples/worker) · [gRPC](grpcflightrec) |
| Follow a failure across services | [Cross-service logs](docs/cross-service.md) · [OpenTelemetry](otelflightrec) |
| Recover logs after a crash | [Crash recovery](docs/crash-recovery.md) |
| Monitor memory and drops | [Prometheus and Grafana](docs/reference.md#prometheus-and-grafana) |

[Full walkthrough](docs/media/walkthrough.svg) · [Design](docs/design.md) · [Troubleshooting](docs/troubleshooting.md) · [Agent guide](skills/flightrec/SKILL.md)

## Project

Before v1.0, minor releases may change the API. Check the [changelog](CHANGELOG.md) before upgrading.

[Contributing](.github/CONTRIBUTING.md) · [Governance](GOVERNANCE.md) · [Report a vulnerability privately](.github/SECURITY.md) · [Apache-2.0 license](LICENSE) · [Artwork credits](docs/media/CREDITS.md)
