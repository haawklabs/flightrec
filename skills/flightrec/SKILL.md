---
name: flightrec
description: Integrate or troubleshoot github.com/haawklabs/flightrec in a Go service using log/slog. Use for per-request buffering, missing debug history, flush triggers, gRPC and OpenTelemetry integration or buffer accounting. Go runtime execution traces use a separate API.
---

# Flightrec

Find where the service creates its handler, attaches request context and finishes requests. Inspect its pinned module version and Go version. Core v0.12.0 requires Go 1.26+. Preserve the existing sink, redaction, router and logging conventions. Use the project's dependency workflow. Add optional modules only where needed.

## Wire the recorder

Wrap the existing sink once. Use the same recorder for both the logger and the scope. Adapt the following to the service's dependency injection.

```go
rec := flightrec.New(flightrec.Options{Next: existingHandler})
logger := slog.New(rec)
handler := flightrec.HTTPMiddleware(rec)(router)
```

- Inside the handler, pass `r.Context()` to `logger.DebugContext` and the other context-aware methods. A missing context or a recorder mismatch bypasses buffering. Preserve context propagation into downstream calls.
- For a job, use the context returned by `flightrec.StartScope`, call `scope.End(ctx, 0)` on every exit and log or trigger a returned error explicitly. End each iteration inside a helper. A defer in the outer loop keeps all jobs open.
- For gRPC, use the separately versioned `grpcflightrec` server interceptors and place panic recovery outside them. For OpenTelemetry, pass the same recorder to `otelflightrec.NewSpanProcessor` in `SpanProcessorOptions.Recorder`. Check the installed API and existing exporter chain to avoid sending spans twice.
- Warn and Error pass through immediately by default. An Error also triggers the scope. `flightrec.Flush(ctx, reason)` marks it for output at End. An unexpected 404 can use `FlushOnStatus` in v0.11.0+. Restrict it to the affected routes.
- For a stalled request, choose `InFlightAfter` based on expected latency. Mark intentionally long streams with `LongRunning` to exempt them from both timers. For per-event history, use child scopes and end each one before waiting again.

## Check the tradeoffs

Use measured record sizes, concurrency and the process budget to choose `MaxPerScope` and `MaxTotal`. Defaults are 256 KiB and 64 MiB. Inspect `Stats().RecordsDroppedPerScopeCap` and `RecordsDroppedTotalCap` separately from healthy discards. A burst of failures can still overwhelm a synchronous sink. Allow for handler overhead, retained data and values referenced by attributes.

Keep sensitive values out of buffered calls. Keep header trust and flush markers off on public services. A journal receives data before downstream redaction. Use signed notices for cross-service retention and propagate an internally controlled trace ID. Retained data can be evicted early.

## Verify the result

Exercise a healthy request, a 502, and overlapping requests with different trace IDs. Parse JSON output and check the healthy summary, absence of healthy debug lines, error timing, ordered history and isolation. Confirm active bytes return to zero after ending scopes with no other active work. Run the service's tests with the race detector where supported. Include the actual checks and any untested assumptions.

[Go reference](https://pkg.go.dev/github.com/haawklabs/flightrec) · [Troubleshooting](https://github.com/haawklabs/flightrec/blob/main/docs/troubleshooting.md) · [Safe deployment](https://github.com/haawklabs/flightrec/blob/main/docs/security.md)
