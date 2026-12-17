// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Command worker shows how to keep debug logs only for failed background jobs.
package main

import (
	"context"
	"io"
	"log/slog"
	"os"

	"github.com/haawklabs/flightrec"
)

func main() {
	runWorker(os.Stdout)
}

func runWorker(out io.Writer) {
	rec := flightrec.New(flightrec.Options{
		Next:          slog.NewJSONHandler(out, nil),
		PassLeveler:   slog.LevelWarn,
		BufferLeveler: slog.LevelDebug,
	})
	logger := slog.New(rec)

	ctx := context.Background()
	for _, id := range []string{"job-1", "job-2", "job-3"} {
		processJob(ctx, rec, logger, id, id == "job-2")
	}
}

func processJob(ctx context.Context, rec *flightrec.Recorder, logger *slog.Logger, id string, fail bool) {
	ctx, scope := flightrec.StartScope(ctx, rec, flightrec.ScopeMeta{
		TraceID: id,
		Method:  "JOB",
		Path:    "sync-invoices",
	})
	// There is no HTTP status. An error log is enough to keep this job's history.
	defer scope.End(ctx, 0)

	logger.DebugContext(ctx, "loaded invoice batch", "count", 3)
	logger.DebugContext(ctx, "validated invoices")
	logger.DebugContext(ctx, "writing invoice summary")
	if fail {
		logger.ErrorContext(ctx, "could not write invoice summary")
	}
}
