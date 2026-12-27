// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
)

func TestStream(t *testing.T) {
	var b bytes.Buffer
	stream(&b)
	d := json.NewDecoder(&b)
	for _, id := range []int{1, 3} {
		for _, level := range []string{"ERROR", "DEBUG"} {
			var rec struct {
				ID    int
				Level string
				Trace string `json:"flightrec.trace_id"`
			}
			if err := d.Decode(&rec); err != nil {
				t.Fatal(err)
			}
			if rec.ID != id || rec.Level != level || rec.Trace != "stream-42" {
				t.Fatal(rec)
			}
		}
	}
	if err := d.Decode(new(any)); err != io.EOF {
		t.Fatalf("expected end of stream, got %v", err)
	}
}
