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

## Using chi or Echo

Reuse the recorder and default logger from the example above. Wrap the router before serving requests and keep using the request context when logging. These alternatives use chi v5 and Echo v4:

```go
package routerexample

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/haawklabs/flightrec"
	"github.com/labstack/echo/v4"
)

func chiRouter(rec *flightrec.Recorder) http.Handler {
	r := chi.NewRouter()
	r.Use(flightrec.HTTPMiddleware(rec))
	r.Get("/checkout", func(w http.ResponseWriter, r *http.Request) {
		slog.DebugContext(r.Context(), "loaded cart")
		w.WriteHeader(http.StatusInternalServerError)
	})
	return r
}

func echoRouter(rec *flightrec.Recorder) http.Handler {
	e := echo.New()
	e.GET("/checkout", func(c echo.Context) error {
		slog.DebugContext(c.Request().Context(), "loaded cart")
		return echo.NewHTTPError(http.StatusInternalServerError)
	})
	return flightrec.HTTPMiddleware(rec)(e)
}
```

Serve either returned handler. Sending `GET /checkout` to it writes HTTP 500 and keeps the buffered `loaded cart` log. The middleware records the request URL path, not the router's route pattern. Wrap the Echo router itself rather than registering Flightrec with `echo.WrapMiddleware`: when a handler returns an error, Echo's central error handler writes the response. The outer wrapper keeps the recording active until that status is written.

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
