// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Command incidents compares the same checkout requests with three log handlers.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/haawklabs/flightrec"
)

var (
	cases = []string{"healthy", "gateway-502", "manual-404", "chosen-404", "stalled"}
	modes = []string{"info", "debug", "flightrec"}
)

func main() {
	for _, id := range cases {
		fmt.Println("\nPOST /checkout ·", id)
		for _, mode := range modes {
			err := run(mode, id, func(phase string, data []byte) {
				for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
					if len(line) == 0 {
						continue
					}
					var row struct {
						Level  string
						Msg    string
						Reason string `json:"flightrec.flush_reason"`
					}
					if err := json.Unmarshal(line, &row); err != nil {
						panic(err)
					}
					fmt.Printf("%-10s %-10s %-5s %-25s %s\n", mode, phase, row.Level, row.Msg, row.Reason)
				}
			})
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}
}

// signalWriter tells the driver when the last buffered step reaches the sink.
// The stalled handler cannot finish until the driver observes this write.
type signalWriter struct {
	bytes.Buffer
	seen chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if bytes.Contains(p, []byte(`"msg":"calling payment provider"`)) && bytes.Contains(p, []byte(`"flightrec.in_flight":true`)) {
		select {
		case w.seen <- struct{}{}:
		default:
		}
	}
	return n, err
}

func run(mode, id string, observe func(string, []byte)) error {
	out := &signalWriter{seen: make(chan struct{}, 1)}
	level := slog.LevelDebug
	if mode == "info" {
		level = slog.LevelInfo
	}
	next := slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level})
	logger := slog.New(next).With("flightrec.trace_id", id)
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger.DebugContext(ctx, "loaded cart")
		logger.DebugContext(ctx, "calling payment provider")
		status := http.StatusOK
		switch id {
		case "gateway-502":
			logger.WarnContext(ctx, "retrying payment")
			logger.ErrorContext(ctx, "payment timed out")
			status = http.StatusBadGateway
		case "manual-404":
			flightrec.Flush(ctx, "missing_order")
			status = http.StatusNotFound
		case "chosen-404":
			status = http.StatusNotFound
		}
		close(started)
		<-release
		w.WriteHeader(status)
	})
	if mode == "flightrec" {
		// The only client here is httptest. Leave header trust off on public routes.
		opts := flightrec.Options{Next: next, TrustRequestTraceIDs: true}
		if id == "chosen-404" {
			opts.FlushOnStatus = func(m flightrec.ScopeMeta, status int) bool {
				return m.Path == "/checkout" && status == http.StatusNotFound
			}
		}
		if id == "stalled" {
			opts.InFlightAfter = 50 * time.Millisecond
		}
		rec := flightrec.New(opts)
		logger = slog.New(rec)
		handler = flightrec.HTTPMiddleware(rec)(handler)
	}
	req := httptest.NewRequest(http.MethodPost, "/checkout", nil)
	req.Header.Set("X-Request-Id", id)
	go func() { defer close(done); handler.ServeHTTP(httptest.NewRecorder(), req) }()
	<-started
	if mode == "flightrec" && id == "stalled" {
		select {
		case <-out.seen:
		case <-time.After(5 * time.Second):
			close(release)
			<-done
			return fmt.Errorf("no in-flight records before timeout")
		}
	}
	n := out.Len()
	observe("in handler", out.Bytes()[:n])
	close(release)
	<-done
	observe("after", out.Bytes()[n:])
	return nil
}
