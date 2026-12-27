// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package prometheus

import (
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/haawklabs/flightrec"
)

func TestScrape(t *testing.T) {
	r := flightrec.New(flightrec.Options{MaxPerScope: 1024})
	h := Handler(r)
	scrape := func() string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "version=0.0.4") {
			t.Fatal(w.Result().Header)
		}
		return w.Body.String()
	}
	log := slog.New(r)
	ctx, s := flightrec.StartScope(t.Context(), r, flightrec.ScopeMeta{TraceID: "private-id", Path: "/private"})
	log.DebugContext(ctx, "detail")
	if got := scrape(); !strings.Contains(got, "flightrec_active_scopes 1\n") || strings.Contains(got, "flightrec_buffered_bytes 0\n") || strings.Contains(got, "private") {
		t.Fatal(got)
	}
	s.End(ctx, 200)
	ctx, s = flightrec.StartScope(t.Context(), r, flightrec.ScopeMeta{})
	log.DebugContext(ctx, strings.Repeat("x", 2048))
	s.End(ctx, 502)
	got := scrape()
	for _, line := range []string{"flightrec_active_scopes 0", "flightrec_buffered_bytes 0", "flightrec_scopes_flushed_total 1", `flightrec_records_dropped_total{limit="scope"} 1`, `flightrec_records_dropped_total{limit="total"} 0`, "flightrec_slow_flushes_skipped_total 0"} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("missing %q in %s", line, got)
		}
	}
}
