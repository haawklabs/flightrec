// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"testing"
)

func TestRunWorker(t *testing.T) {
	var out bytes.Buffer
	runWorker(&out)

	type logLine struct {
		TraceID     string `json:"flightrec.trace_id"`
		Level       string `json:"level"`
		Message     string `json:"msg"`
		Dropped     int    `json:"flightrec.dropped_records"`
		FlushReason string `json:"flightrec.flush_reason"`
		Status      *int   `json:"status"`
	}

	want := []logLine{
		{TraceID: "job-1", Level: "INFO", Message: "request completed", Dropped: 3},
		{TraceID: "job-2", Level: "ERROR", Message: "could not write invoice summary"},
		{TraceID: "job-2", Level: "DEBUG", Message: "loaded invoice batch", FlushReason: "error_log"},
		{TraceID: "job-2", Level: "DEBUG", Message: "validated invoices", FlushReason: "error_log"},
		{TraceID: "job-2", Level: "DEBUG", Message: "writing invoice summary", FlushReason: "error_log"},
		{TraceID: "job-3", Level: "INFO", Message: "request completed", Dropped: 3},
	}

	scanner := bufio.NewScanner(&out)
	for i, expected := range want {
		if !scanner.Scan() {
			t.Fatalf("missing log line %d (scan error: %v)", i+1, scanner.Err())
		}
		var got logLine
		if err := json.Unmarshal(scanner.Bytes(), &got); err != nil {
			t.Fatalf("decode log line %d: %v", i+1, err)
		}
		if got != expected {
			t.Errorf("log line %d = %+v; want %+v", i+1, got, expected)
		}
	}
	if scanner.Scan() {
		t.Errorf("unexpected extra log line: %s", scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read log: %v", err)
	}
}
