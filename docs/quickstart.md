# Quickstart

## Install

```bash
go get github.com/haawklabs/flightrec
```

Requires Go 1.26 or later.

## Add it to a service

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
		slog.DebugContext(r.Context(), "loaded cart", "items", 3)
		w.WriteHeader(http.StatusOK)
	})

	http.ListenAndServe(":8080", flightrec.HTTPMiddleware(rec)(mux))
}
```

The three changes are: create the recorder around your handler, set it as the default logger, wrap your router. Log with the `...Context` functions so each record is tied to its request.

## Keep a request that did not fail

Call `Flush` anywhere in the request. The reason appears on every flushed record.

```go
if order.Total != charged {
	flightrec.Flush(ctx, "payment mismatch")
}
```

## Background jobs and queue consumers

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

## gRPC and OpenTelemetry

[`grpcflightrec`](../grpcflightrec) provides server and client interceptors. [`otelflightrec`](../otelflightrec) exports a healthy trace's root span only and a failed trace in full, using the same triggers as the logs.

## Next steps

- [Keep logs across services](cross-service.md) when a failure deep in a call chain should keep every caller's logs.
- [Survive a hard kill](crash-recovery.md) to recover the requests that were in flight when the process died.
- [Reference](reference.md) for every option and limit.
