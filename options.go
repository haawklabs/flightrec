// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package flightrec

import (
	"log/slog"
	"time"
	"unsafe"
)

const (
	// DefaultMaxPerScope is the default per-request buffer cap (256 KB).
	DefaultMaxPerScope int64 = 256 << 10
	// DefaultMaxTotal is the default process-wide buffer cap (64 MB).
	DefaultMaxTotal int64 = 64 << 20
	// DefaultMaxRetained is the default cap on retained scope bytes (16 MB).
	DefaultMaxRetained int64 = 16 << 20

	initialRingCapacity = 24
	maxPooledRingCap    = 512

	entrySlotSize = int64(unsafe.Sizeof(bufferedEntry{}))
)

// Options configures a Recorder.
type Options struct {
	// Next is the underlying slog.Handler where passed-through, flushed,
	// and healthy summary records are written. If nil, a default JSONHandler
	// writing to io.Discard is used.
	//
	// Outside a request scope, Next.Enabled and Next.Handle are called
	// directly. Inside a request scope, PassLeveler and BufferLeveler govern
	// buffering, and flushed records are sent directly to Next.Handle
	// regardless of Next's configured level.
	Next slog.Handler

	// PassLeveler is the minimum level written immediately to Next without
	// buffering inside a scope. Defaults to slog.LevelWarn when nil.
	PassLeveler slog.Leveler

	// BufferLeveler is the minimum level stored in a request scope's buffer
	// and emitted only if the scope triggers. Defaults to slog.LevelDebug
	// when nil.
	BufferLeveler slog.Leveler

	// SlowAfter triggers a scope flush when a request's total duration
	// meets or exceeds this threshold. Zero disables slow-request triggering.
	SlowAfter time.Duration

	// InFlightAfter writes the buffered records of a request that is still
	// running after this long, instead of holding them until it ends, so a
	// request that hangs is visible. The first write adds a Warn record,
	// "request still running"; records logged later are written every
	// InFlightAfter/4 until the request ends. These records carry
	// flightrec.in_flight. A request not already triggered is triggered with
	// reason slow_request. gRPC streams, hijacked HTTP connections and scopes
	// marked with LongRunning are exempt. A value below SlowAfter is raised
	// to SlowAfter. Zero disables it.
	InFlightAfter time.Duration

	// MaxSlowFlushesPerSecond caps how many requests per second are kept only
	// for being slow (SlowAfter or InFlightAfter), so a stall that slows every
	// request at once does not write every buffer at once. Requests over the
	// cap are handled as healthy, with flightrec.flush_skipped on their summary
	// line, and counted in Stats.SlowFlushesSkipped. Errors, 5xx, panics,
	// Flush and remote flushes are never capped. Zero means no cap.
	MaxSlowFlushesPerSecond int

	// FlushOnStatus chooses responses below 500 to keep, for services where a
	// 404 or 409, say, can be their own fault. The flush reason is http_ and
	// the status, such as http_404, and a "request completed" line follows the
	// records with the status, path and duration. It can only add requests: a
	// 5xx is kept without calling it.
	//
	// It is called at most once per scope, synchronously: by HTTPMiddleware
	// just before the final response headers, an implicit 200 or a 101
	// included, and for scopes started with StartScope by End, for statuses 1
	// to 499. It is not called for a scope already triggered when checked, for
	// gRPC, or when a handler panics or hijacks the connection before writing
	// a status. A concurrent trigger can still win before or during the call;
	// the first reason is kept. An End during the call takes effect after it.
	// It must be fast and safe for concurrent use. A panic in it counts as
	// false and in Stats.FlushOnStatusPanics.
	//
	// Clients can cause a 404 whenever they like, so match on meta.Path or
	// meta.Method where you can. No cap applies: if the service itself breaks
	// and every request matches, every request is written.
	FlushOnStatus func(meta ScopeMeta, status int) bool

	// MaxPerScope caps buffered bytes (including ring-buffer slot capacity)
	// for a single request scope. Defaults to DefaultMaxPerScope (256 KB)
	// when <= 0.
	MaxPerScope int64

	// MaxTotal caps buffered bytes (including ring-buffer slot capacity)
	// across all active scopes in the process. Defaults to DefaultMaxTotal
	// (64 MB) when <= 0.
	MaxTotal int64

	// TrustRequestTraceIDs lets HTTPMiddleware and the gRPC helpers (including
	// any GRPCMetadataExtractor passed to them) take trace IDs from
	// traceparent, X-Trace-Id and X-Request-Id on incoming requests. Off by
	// default, because a client could choose the trace ID that groups its
	// requests; the trace ID then comes from an active OpenTelemetry span or
	// is generated. Set it on services that only your own services call.
	TrustRequestTraceIDs bool

	// EnableFlushMarker lets triggered scopes mark their responses with
	// FlushHeader (gRPC: a trailer), so callers keep their logs too. Off by
	// default, because the marker tells a client that an error was logged.
	// Set it on services that only your own services call.
	EnableFlushMarker bool

	// Retain keeps the buffer of a healthy scope for this long after the scope
	// ends, so a failure reported later for the same trace ID can still write
	// it with Recorder.FlushTrace (or, with a notifier, from another service).
	// Zero disables retention. See also MaxRetained.
	Retain time.Duration

	// MaxRetained caps the bytes held by retained scopes, separately from
	// MaxTotal. When it is reached the oldest retained scopes are dropped.
	// Defaults to DefaultMaxRetained (16 MB) when Retain is set and this is
	// <= 0.
	MaxRetained int64

	// DisableHealthySummary disables writing the single summary log line when
	// a healthy (untriggered) scope completes.
	DisableHealthySummary bool

	// TraceExtractor optionally extracts a W3C TraceID and SpanID from ctx at
	// log and scope-start time. When nil, the bridge registered via
	// RegisterDefaultTraceBridge (automatically set by importing otelflightrec)
	// is used.
	TraceExtractor TraceExtractor

	// TraceInjector optionally injects the log-time TraceContext back into ctx
	// when flushing buffered records to Next.Handle. When nil, the bridge
	// registered via RegisterDefaultTraceBridge is used.
	TraceInjector TraceInjector

	// Now returns the current time. Defaults to time.Now.
	Now func() time.Time
}

func (st *recorderState) passLevel() slog.Level {
	return st.passLeveler.Level()
}

func (st *recorderState) bufferLevel() slog.Level {
	return st.bufferLeveler.Level()
}
