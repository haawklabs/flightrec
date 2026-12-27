// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Command stream simulates a server-sent event loop with two encoding failures.
package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"os"

	"github.com/haawklabs/flightrec"
)

func main() { stream(os.Stdout) }

func stream(w io.Writer) {
	rec := flightrec.New(flightrec.Options{Next: slog.NewJSONHandler(w, nil), DisableHealthySummary: true})
	logger := slog.New(rec)
	ctx, parent := flightrec.StartScope(context.Background(), rec, flightrec.ScopeMeta{TraceID: "stream-42"})
	defer parent.End(ctx, 200)
	flightrec.LongRunning(ctx)
	for id, value := range []float64{1, math.NaN(), 3, math.Inf(1), 5} {
		// Start only after receiving an event. Each child inherits the stream trace.
		event, scope := flightrec.StartScope(ctx, rec, flightrec.ScopeMeta{Method: "SSE"})
		logger.DebugContext(event, "encoding event", "id", id)
		if _, err := json.Marshal(value); err != nil {
			logger.ErrorContext(event, "encode failed", "id", id, "err", err)
		}
		scope.End(event, 0)
	}
}
