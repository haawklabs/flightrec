// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Package prometheus shows how to expose a recorder on a private metrics mux
// without importing a metrics SDK or creating another HTTP server.
package prometheus

import (
	"fmt"
	"net/http"

	"github.com/haawklabs/flightrec"
)

// Handler serves a fixed set of Prometheus text metrics for one recorder.
// Keep it off the public application mux and outside Flightrec middleware.
func Handler(rec *flightrec.Recorder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s := rec.Stats()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = fmt.Fprintf(w, `# HELP flightrec_active_scopes Scopes that have not ended.
# TYPE flightrec_active_scopes gauge
flightrec_active_scopes %d
# HELP flightrec_buffered_bytes Active buffer slots and payloads in bytes.
# TYPE flightrec_buffered_bytes gauge
flightrec_buffered_bytes %d
# HELP flightrec_scopes_flushed_total Scopes flushed at completion.
# TYPE flightrec_scopes_flushed_total counter
flightrec_scopes_flushed_total %d
# HELP flightrec_records_dropped_total Records lost to memory limits, excluding healthy discards.
# TYPE flightrec_records_dropped_total counter
flightrec_records_dropped_total{limit="scope"} %d
flightrec_records_dropped_total{limit="total"} %d
# HELP flightrec_slow_flushes_skipped_total Slow flushes skipped by the rate limit.
# TYPE flightrec_slow_flushes_skipped_total counter
flightrec_slow_flushes_skipped_total %d
`, s.ActiveScopes, s.BufferedBytes, s.ScopesFlushed, s.RecordsDroppedPerScopeCap, s.RecordsDroppedTotalCap, s.SlowFlushesSkipped)
	})
}
