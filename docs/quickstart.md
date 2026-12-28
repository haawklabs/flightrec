# Quickstart

## Run a checkout

With Go 1.26 or later, compare 1,000 synthetic requests against always-on debug logging.

```sh
go run github.com/haawklabs/flightrec/examples/demo@v0.12.0
```

Look for `Failed trace check:   PASS`. The demo checks a failed request's 20 debug steps and error. At 1% failures this workload emits 1,200 lines instead of 20,010. See [the benchmark method](benchmarks.md).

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

The three changes are: create the recorder around your handler, set it as the default logger, wrap your router. Log with the `...Context` functions so each record is tied to its request.

Save the example as `main.go` in your Go module and run `go run main.go`. In another terminal, send one successful checkout and one simulated failure.

```sh
curl -i -X POST http://127.0.0.1:8080/checkout
curl -i -X POST 'http://127.0.0.1:8080/checkout?fail=1'
```

The 200 produces a summary with three discarded records. For the 502, look for the error followed by the two debug records and the info record.

<a id="keep-a-request-that-did-not-fail" name="keep-a-request-that-did-not-fail"></a>

## Keep requests that succeed but are wrong

A request can return HTTP 200 even when something is wrong. Use `flightrec.Flush` to keep the buffered logs when a check in your application finds a mismatch that does not change the HTTP response.

```go
func inventoryCount(expected, scanned int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		slog.DebugContext(ctx, "checked inventory", "expected", expected, "scanned", scanned)
		if scanned != expected {
			flightrec.Flush(ctx, "inventory count mismatch")
		}
		w.WriteHeader(http.StatusOK)
	}
}
```

Register the handler on the router above with `mux.Handle("/inventory-count", inventoryCount(12, 11))`. Both a match and a mismatch return HTTP 200. On a mismatch, the middleware writes the buffered records when the request ends, with `flightrec.flush_reason` set to `"inventory count mismatch"`. If the counts match and no other trigger fires, the usual healthy-request summary is written instead.

Call `Flush` before the request scope ends. After a healthy request ends, its buffer is normally discarded. If you enabled `Options.Retain` and still have the request's trace ID, call `Recorder.FlushTrace(ctx, traceID, reason)` while the buffer is still retained. If a reconciliation job finds the mismatch after that window, log it in the job; it cannot recover the original request's buffer.

## Background jobs and queue consumers

Logs outside a request go straight to your handler. Open a scope around each job and trigger it on a returned error or panic; success needs only a summary. An earlier error log already triggers the scope, and its reason is kept.

```go
func processJob(ctx context.Context, rec *flightrec.Recorder, jobID string) (err error) {
	ctx, scope := flightrec.StartScope(ctx, rec, flightrec.ScopeMeta{
		TraceID: jobID,
		Method:  "JOB",
		Path:    "sync-invoices",
	})
	defer scope.End(ctx, 0) // Jobs have no HTTP status.
	defer func() {
		if p := recover(); p != nil {
			scope.Trigger("panic")
			panic(p)
		}
		if err != nil {
			scope.Trigger("job_error")
		}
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
