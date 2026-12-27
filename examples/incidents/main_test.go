// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func TestIncidents(t *testing.T) {
	debug := []string{"loaded cart", "calling payment provider"}
	immediate := []string{"retrying payment", "payment timed out"}
	for _, id := range cases {
		for _, mode := range modes {
			t.Run(id+"/"+mode, func(t *testing.T) {
				var during, after []string
				err := run(mode, id, func(phase string, p []byte) {
					for _, line := range bytes.Split(p, []byte{'\n'}) {
						if len(line) == 0 {
							continue
						}
						var m map[string]any
						if e := json.Unmarshal(line, &m); e != nil {
							t.Error(e)
							continue
						}
						if m["flightrec.trace_id"] != id {
							t.Errorf("wrong trace %v", m)
						}
						msg, _ := m["msg"].(string)
						if phase == "in handler" {
							during = append(during, msg)
						} else {
							after = append(after, msg)
						}
						if mode == "flightrec" && id == "stalled" && phase == "in handler" && m["flightrec.in_flight"] != true {
							t.Errorf("missing in-flight marker %v", m)
						}
						if mode == "flightrec" && id == "healthy" && (m["status"] != float64(200) || m["flightrec.dropped_records"] != float64(2)) {
							t.Errorf("unexpected summary %v", m)
						}
						if mode == "flightrec" && m["level"] == "DEBUG" {
							reason := map[string]string{"gateway-502": "error_log", "manual-404": "missing_order", "chosen-404": "http_404", "stalled": "slow_request"}[id]
							if m["flightrec.flush_reason"] != reason {
								t.Errorf("incorrect trigger %v", m)
							}
						}
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				var early, late []string
				if mode == "debug" {
					early = slices.Clone(debug)
				}
				if id == "gateway-502" {
					early = append(early, immediate...)
				}
				if mode == "flightrec" {
					switch id {
					case "healthy":
						late = []string{"request completed"}
					case "stalled":
						early = append([]string{"request still running"}, debug...)
						late = []string{"request completed"}
					case "chosen-404":
						late = append(slices.Clone(debug), "request completed")
					default:
						late = debug
					}
				}
				if !slices.Equal(during, early) || !slices.Equal(after, late) {
					t.Errorf("got %v / %v, want %v / %v", during, after, early, late)
				}
			})
		}
	}
}
