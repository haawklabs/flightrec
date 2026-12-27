// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Command flightrec reconstructs one trace from newline-delimited slog JSON.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

func main() {
	replay := flag.Bool("replay", false, "emit original JSON in timestamp order, waiting at most one second per gap")
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "Usage: flightrec [-replay] TRACE_ID < records.jsonl")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 || flag.Arg(0) == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(os.Stdin, os.Stdout, flag.Arg(0), *replay, time.Sleep); err != nil {
		fmt.Fprintln(os.Stderr, "flightrec:", err)
		os.Exit(1)
	}
}

type event struct {
	at  time.Time
	raw string
}

// slog allows application attributes with the same names as metadata.
// A map would silently let the last value change trace membership or order.
func metadata(raw []byte) (id, stamp json.RawMessage, err error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, nil, fmt.Errorf("expected a JSON object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, nil, err
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, nil, err
		}
		switch key {
		case "flightrec.trace_id":
			if id != nil {
				return nil, nil, fmt.Errorf("duplicate flightrec.trace_id")
			}
			id = value
		case "time":
			if stamp != nil {
				return nil, nil, fmt.Errorf("duplicate time")
			}
			stamp = value
		}
	}
	if _, err := d.Token(); err != nil || len(bytes.TrimSpace(raw[d.InputOffset():])) != 0 {
		return nil, nil, fmt.Errorf("expected a single JSON object")
	}
	return id, stamp, nil
}

func run(in io.Reader, out io.Writer, trace string, replay bool, wait func(time.Duration)) error {
	// Error records often reach the sink before their buffered history.
	// Hold only the selected trace, bounded even for very small records.
	var events []event
	remaining := 8 << 20
	scanner := bufio.NewScanner(in)
	scanner.Buffer(nil, 1<<20)
	for line := 1; scanner.Scan(); line++ {
		raw := scanner.Bytes()
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		traceID, stamp, err := metadata(raw)
		if err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
		var id string
		if json.Unmarshal(traceID, &id) != nil || id != trace {
			continue
		}
		var at time.Time
		if json.Unmarshal(stamp, &at) != nil || at.IsZero() {
			return fmt.Errorf("line %d: expected RFC3339 time", line)
		}
		remaining -= len(raw)
		if remaining < 0 || len(events) >= 10000 {
			return fmt.Errorf("trace exceeds 8 MiB or 10000 events")
		}
		events = append(events, event{at, string(raw)})
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read JSON lines (1 MiB line limit): %w", err)
	}
	if len(events) == 0 {
		return fmt.Errorf("no matching trace")
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.at.Compare(b.at) })
	previous := events[0].at
	for _, e := range events {
		line := e.raw
		if replay {
			wait(min(e.at.Sub(previous), time.Second))
			previous = e.at
		} else {
			var row struct {
				Level  string
				Msg    string
				Reason string `json:"flightrec.flush_reason"`
			}
			if json.Unmarshal([]byte(e.raw), &row) != nil {
				return fmt.Errorf("expected slog level, msg and flush reason strings")
			}
			line = fmt.Sprintf("+%s %q %q", e.at.Sub(events[0].at), row.Level, row.Msg)
			if row.Reason != "" {
				line += fmt.Sprintf(" reason=%q", row.Reason)
			}
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}
