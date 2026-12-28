// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Command worker shows how to keep debug logs only for failed background jobs.
package main

import (
	"context"
	"errors"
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
		err := processJob(ctx, rec, id, func(ctx context.Context) error {
			logger.DebugContext(ctx, "loaded invoice batch", "count", 3)
			logger.DebugContext(ctx, "validated invoices")
			logger.DebugContext(ctx, "writing invoice summary")
			if id == "job-2" {
				return errors.New("could not write invoice summary")
			}
			return nil
		})
		if err != nil {
			logger.ErrorContext(ctx, "job failed", "job", id, "err", err)
		}
	}
}

func processJob(ctx context.Context, rec *flightrec.Recorder, id string, work func(context.Context) error) (err error) {
	ctx, scope := flightrec.StartScope(ctx, rec, flightrec.ScopeMeta{
		TraceID: id,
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
	return work(ctx)
}
