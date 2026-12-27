// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haawklabs/flightrec"
)

func TestTimeline(t *testing.T) {
	const (
		failure = `{"time":"2026-12-27T10:00:02Z","flightrec.trace_id":"a","level":"ERROR","msg":"failed","attempt":2}`
		other   = `{"flightrec.trace_id":"ab","msg":"other"}`
		first   = `{"time":"2026-12-27T11:00:00+01:00","flightrec.trace_id":"a","level":"DEBUG","msg":"cart","flightrec.flush_reason":"error_log"}`
		second  = `{"time":"2026-12-27T10:00:00Z","flightrec.trace_id":"a","level":"INFO","msg":"pay"}`
	)
	input := failure + "\n" + other + "\n\n" + first + "\n" + second
	var buf bytes.Buffer
	if err := run(strings.NewReader(input), &buf, "a", false, nil); err != nil {
		t.Fatal(err)
	}
	if buf.String() != `+0s "DEBUG" "cart" reason="error_log"
+0s "INFO" "pay"
+2s "ERROR" "failed"
` {
		t.Fatal(buf.String())
	}
	buf.Reset()
	var gaps []time.Duration
	if err := run(strings.NewReader(input), &buf, "a", true, func(d time.Duration) { gaps = append(gaps, d) }); err != nil {
		t.Fatal(err)
	}
	if buf.String() != first+"\n"+second+"\n"+failure+"\n" || !slices.Equal(gaps, []time.Duration{0, 0, time.Second}) {
		t.Fatal(buf.String(), gaps)
	}
}

func TestRecorder(t *testing.T) {
	var logs, out bytes.Buffer
	r := flightrec.New(flightrec.Options{Next: slog.NewJSONHandler(&logs, nil)})
	ctx, s := flightrec.StartScope(t.Context(), r, flightrec.ScopeMeta{TraceID: "req-42"})
	l := slog.New(r)
	l.DebugContext(ctx, "loaded\ncart")
	l.ErrorContext(ctx, "payment failed")
	s.End(ctx, 502)
	if err := run(&logs, &out, "req-42", false, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"loaded\ncart" reason="error_log"`) || !strings.Contains(out.String(), "payment failed") {
		t.Fatal(out.String())
	}
}

func TestInvalidInput(t *testing.T) {
	row := `{"flightrec.trace_id":"a","time":"2026-12-27T10:00:02Z"}` + "\n"
	for _, in := range []string{"", `{"msg":"other"}`, "bad", `{"flightrec.trace_id":"a"}`, strings.Repeat("x", 1<<20), strings.Repeat(row, 10001)} {
		if err := run(strings.NewReader(in), io.Discard, "a", false, nil); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
	if err := run(strings.NewReader(row), io.Discard, "a", false, nil); err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	_ = r.Close()
	if err := run(strings.NewReader(row), w, "a", false, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestAmbiguousMetadata(t *testing.T) {
	for _, key := range []string{"flightrec.trace_id", "time"} {
		var logs, out bytes.Buffer
		r := flightrec.New(flightrec.Options{Next: slog.NewJSONHandler(&logs, nil)})
		ctx, s := flightrec.StartScope(t.Context(), r, flightrec.ScopeMeta{TraceID: "real"})
		slog.New(r).ErrorContext(ctx, "failed", key, "other")
		s.End(ctx, 500)
		err := run(&logs, &out, "other", true, nil)
		if err == nil || !strings.Contains(err.Error(), "duplicate "+key) || out.Len() != 0 {
			t.Fatalf("key %q: got %v, output %q", key, err, out.String())
		}
	}
}
