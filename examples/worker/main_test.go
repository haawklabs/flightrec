// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/haawklabs/flightrec"
)

func TestRunWorker(t *testing.T) {
	var out bytes.Buffer
	runWorker(&out)

	want := []logLine{
		{TraceID: "job-1", Level: "INFO", Message: "request completed", Dropped: 3},
		{TraceID: "job-2", Level: "DEBUG", Message: "loaded invoice batch", FlushReason: "job_error"},
		{TraceID: "job-2", Level: "DEBUG", Message: "validated invoices", FlushReason: "job_error"},
		{TraceID: "job-2", Level: "DEBUG", Message: "writing invoice summary", FlushReason: "job_error"},
		{Level: "ERROR", Message: "job failed"},
		{TraceID: "job-3", Level: "INFO", Message: "request completed", Dropped: 3},
	}

	if got := readLogs(t, &out); !slices.Equal(got, want) {
		t.Fatalf("records = %+v; want %+v", got, want)
	}
}

type logLine struct {
	TraceID     string `json:"flightrec.trace_id"`
	Level       string `json:"level"`
	Message     string `json:"msg"`
	Dropped     int    `json:"flightrec.dropped_records"`
	FlushReason string `json:"flightrec.flush_reason"`
	Status      *int   `json:"status"`
}

func readLogs(t *testing.T, out *bytes.Buffer) []logLine {
	t.Helper()
	var records []logLine
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		var row logLine
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		records = append(records, row)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func TestProcessJob(t *testing.T) {
	jobErr := errors.New("job failed")
	panicValue := new(int)
	for _, tc := range []struct {
		name     string
		logged   bool
		err      error
		panicked bool
		want     []string
	}{
		{"healthy", false, nil, false, []string{"request completed:"}},
		{"returned error", false, jobErr, false, []string{"working:job_error"}},
		{"logged and returned error", true, jobErr, false, []string{"already logged:", "working:error_log"}},
		{"panic", false, nil, true, []string{"working:panic"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			rec := flightrec.New(flightrec.Options{Next: slog.NewJSONHandler(&out, nil), PassLeveler: slog.LevelWarn, BufferLeveler: slog.LevelDebug})
			logger := slog.New(rec)
			var gotErr error
			var gotPanic any
			func() {
				defer func() { gotPanic = recover() }()
				gotErr = processJob(context.Background(), rec, "test-job", func(ctx context.Context) error {
					logger.DebugContext(ctx, "working")
					if tc.logged {
						logger.ErrorContext(ctx, "already logged")
					}
					if tc.panicked {
						panic(panicValue)
					}
					return tc.err
				})
			}()
			if tc.panicked && gotPanic != panicValue || !tc.panicked && gotPanic != nil {
				t.Fatalf("unexpected panic value: %v", gotPanic)
			}
			if gotErr != tc.err {
				t.Fatalf("returned error = %v; want original %v", gotErr, tc.err)
			}
			var got []string
			for _, row := range readLogs(t, &out) {
				if row.Message == "request completed" && row.Dropped != 1 {
					t.Errorf("healthy summary dropped %d records; want 1", row.Dropped)
				}
				got = append(got, row.Message+":"+row.FlushReason)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("records = %q; want %q", got, tc.want)
			}
		})
	}
}
