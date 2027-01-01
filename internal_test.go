// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package flightrec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haawklabs/flightrec/internal/notify"
	"github.com/haawklabs/flightrec/internal/traceid"
)

var update = flag.Bool("update", false, "rewrite testdata/golden files")

// normalize replaces the values that change between runs: times, durations
// and the host name.
func normalize(b []byte) []byte {
	for _, r := range []struct {
		re   *regexp.Regexp
		repl string
	}{
		{regexp.MustCompile(`"(time|start|flightrec.recovered_process_start)":"[^"]*"`), `"$1":"<time>"`},
		{regexp.MustCompile(`"duration":\d+`), `"duration":<duration>`},
		{regexp.MustCompile(`"flightrec.recovered_host":"[^"]*"`), `"flightrec.recovered_host":"<host>"`},
	} {
		b = r.re.ReplaceAll(b, []byte(r.repl))
	}
	return b
}

// checkGolden compares out with testdata/golden/name.jsonl.
func checkGolden(t *testing.T, name string, out []byte) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name+".jsonl")
	got := normalize(out)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -run TestGolden -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s output changed:\n got:\n%s\nwant:\n%s", name, got, want)
	}
}

type goldenOrder struct {
	ID    int    `json:"id"`
	State string `json:"state"`
}

// TestGolden pins the exact lines flightrec writes in each situation.
func TestGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
		run  func(rec *Recorder, log *slog.Logger)
	}{
		{"healthy", Options{}, func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "req-1", Method: "GET", Path: "/orders"})
			log.DebugContext(ctx, "loaded cart", "items", 3)
			sc.End(ctx, 200)
		}},
		{"error_log", Options{}, func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "req-2", Method: "POST", Path: "/checkout"})
			log.DebugContext(ctx, "loaded cart", "items", 3)
			log.InfoContext(ctx, "calling provider", "provider", "acme")
			log.ErrorContext(ctx, "provider timed out", "err", errors.New("deadline exceeded"))
			sc.End(ctx, 200)
		}},
		{"status_5xx", Options{}, func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "req-3"})
			log.With("service", "checkout").WithGroup("req").DebugContext(ctx, "step", "n", 1, "order", goldenOrder{ID: 7, State: "new"})
			sc.End(ctx, 503)
		}},
		{"explicit_flush", Options{}, func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "req-4"})
			log.DebugContext(ctx, "totals differ")
			Flush(ctx, "payment mismatch")
			sc.End(ctx, 200)
		}},
		// One record larger than MaxPerScope is dropped by itself; unlike
		// filling the ring, this does not depend on the platform's slot size.
		{"truncated", Options{MaxPerScope: 8 << 10}, func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "req-5"})
			log.DebugContext(ctx, "small-1")
			log.DebugContext(ctx, "huge", "blob", strings.Repeat("x", 16<<10))
			log.DebugContext(ctx, "small-2")
			sc.End(ctx, 500)
		}},
		{"retained_flush", Options{Retain: time.Minute}, func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "req-6"})
			log.DebugContext(ctx, "queued email", "order", &goldenOrder{ID: 9, State: "paid"})
			sc.End(ctx, 200)
			rec.FlushTrace(context.Background(), "req-6", "downstream failure")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			tc.opts.Next = slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})
			tc.opts.PassLeveler = slog.LevelWarn
			tc.opts.BufferLeveler = slog.LevelDebug
			rec := New(tc.opts)
			tc.run(rec, slog.New(rec))
			checkGolden(t, tc.name, out.Bytes())
		})
	}
}

func TestWithSigningKeyRejectsShortKeys(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("short key accepted")
		}
	}()
	WithSigningKey([]byte("short"))
}

// FuzzNotifierReceive feeds arbitrary bus messages to the receive path, with
// and without a signing key: it must never panic, and only well-formed
// messages may reach the inbox.
func FuzzNotifierReceive(f *testing.F) {
	key := bytes.Repeat([]byte("k"), 32)
	good, _ := json.Marshal(notify.Message{Version: notify.Version, Origin: "other", Notices: []notify.Notice{{TraceID: "t-1", Reason: "http_500"}}})
	f.Add(good)
	f.Add(notify.Sign(key, good, time.Now()))
	f.Add([]byte(`{"v":1,"o":"x","n":[{"t":"a b","r":"zzz"}]}`))
	f.Fuzz(func(t *testing.T, msg []byte) {
		for _, keys := range [][][]byte{nil, {key}} {
			rec := New(Options{Next: slog.DiscardHandler})
			h := &notifierHub{
				st:       rec.state,
				origin:   "self",
				keys:     keys,
				inbox:    make(chan notify.Notice, notifierQueueSize),
				received: notify.NewRecentSet(notifierRecentSize, notifierRecentTTL, rec.state.now),
			}
			h.receive(msg)
			for len(h.inbox) > 0 {
				n := <-h.inbox
				if !traceid.Valid(n.TraceID) || !ValidMarker(n.Reason) {
					t.Fatalf("invalid notice reached the inbox: %+v", n)
				}
			}
		}
	})
}

func TestRetainedScopesExpireWithoutTraffic(t *testing.T) {
	rec := New(Options{Next: slog.NewJSONHandler(io.Discard, nil), Retain: 30 * time.Millisecond})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "t"})
	log.DebugContext(ctx, "x")
	sc.End(ctx, 200)

	set := &rec.state.retained
	deadline := time.Now().Add(2 * time.Second)
	for {
		set.mu.Lock()
		n, timerSet := set.order.Len(), set.timer != nil
		set.mu.Unlock()
		if n == 0 && !timerSet {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("retained scope still held after its window with no other calls: n=%d timer=%v", n, timerSet)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExtractHTTPTraceIDLimits(t *testing.T) {
	long := strings.Repeat("a", traceid.MaxLen)
	for _, tc := range []struct {
		name      string
		traceIDs  []string
		requestID string
		want      string
	}{
		{"plain request ID", nil, "req-1041", "req-1041"},
		{"maximum length", []string{long}, "", long},
		{"too long falls through", []string{long + "a"}, "req-1", "req-1"},
		{"invalid characters fall through", []string{"a b"}, "req-2", "req-2"},
		{"first valid repeated value wins", []string{"bad value", "trace-3"}, "", "trace-3"},
		{"request ID middleware format", nil, "api-7f9c/AbCdEf1234-000042", "api-7f9c/AbCdEf1234-000042"},
		{"base64", []string{"q83vEjRWeJA+/w=="}, "", "q83vEjRWeJA+/w=="},
		{"control characters", []string{"id\x00x"}, "", ""},
		{"non-ASCII", []string{"trace-é"}, "", ""},
		{"JSON breaking", []string{`x","admin":true`}, "", ""},
		{"trimmed", []string{"  trace-9  "}, "", "trace-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.traceIDs != nil {
				h["X-Trace-Id"] = tc.traceIDs
			}
			if tc.requestID != "" {
				h["X-Request-Id"] = []string{tc.requestID}
			}
			if got := extractHTTPTraceID(h); got != tc.want {
				t.Errorf("extractHTTPTraceID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtractTraceIDFromMetadataLimits(t *testing.T) {
	md := map[string][]string{
		"x-trace-id":   {strings.Repeat("z", traceid.MaxLen+1)},
		"x-request-id": {"bad value", "req-77"},
	}
	if got := ExtractTraceIDFromMetadata(md); got != "req-77" {
		t.Errorf("ExtractTraceIDFromMetadata = %q, want req-77", got)
	}
}

func TestMiddlewareTraceIDSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   Options
		header string
		want   func(string) bool
	}{
		{"valid header is used", Options{TrustRequestTraceIDs: true, EnableFlushMarker: true}, "req-1041", func(id string) bool { return id == "req-1041" }},
		{"invalid header is replaced by a generated ID", Options{TrustRequestTraceIDs: true, EnableFlushMarker: true}, "a b c", isGeneratedID},
		{"defaults ignore a valid header", Options{}, "req-1041", isGeneratedID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opts.Next = slog.NewJSONHandler(io.Discard, nil)
			rec := New(tc.opts)
			var got string
			h := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = TraceID(r.Context())
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-Request-Id", tc.header)
			h.ServeHTTP(httptest.NewRecorder(), req)
			if !tc.want(got) {
				t.Errorf("trace ID = %q", got)
			}
		})
	}
}

func TestGRPCTraceIDSource(t *testing.T) {
	st := func(o Options) *recorderState { o.Next = slog.DiscardHandler; return New(o).state }
	plain, ignore := st(Options{TrustRequestTraceIDs: true, EnableFlushMarker: true}), st(Options{})
	ctx := WithIncomingMetadata(context.Background(), map[string][]string{"x-request-id": {"req-9"}})
	if got := resolveGRPCTraceID(ctx, plain, nil); got != "req-9" {
		t.Errorf("metadata trace ID = %q, want req-9", got)
	}
	if got := resolveGRPCTraceID(ctx, ignore, nil); got != "" {
		t.Errorf("with default options, trace ID = %q, want empty (generated later)", got)
	}
	custom := func(context.Context) string { return "custom-id" }
	if got := resolveGRPCTraceID(ctx, ignore, custom); got != "" {
		t.Errorf("with ignore set, a custom extractor was used: %q", got)
	}
	bad := func(context.Context) string { return "has space" }
	if got := resolveGRPCTraceID(ctx, plain, bad); got != "req-9" {
		t.Errorf("invalid custom extractor result was used: %q", got)
	}
	// An active span wins over metadata: StartScope takes the span's trace.
	span := st(Options{TraceExtractor: func(context.Context) TraceContext { return TraceContext{TraceID: [16]byte{7}} }})
	if got := resolveGRPCTraceID(ctx, span, custom); got != "" {
		t.Errorf("with an active span, trace ID = %q, want empty (taken from the span)", got)
	}
}

// TestActiveSpanBeatsRequestHeaders checks that HTTPMiddleware files the
// scope under the active span's trace, not under a request header such as
// the X-Request-Id a proxy adds.
func TestActiveSpanBeatsRequestHeaders(t *testing.T) {
	spanTC := TraceContext{TraceID: [16]byte{0xab, 1}}
	rec := New(Options{Next: slog.DiscardHandler, TraceExtractor: func(context.Context) TraceContext { return spanTC }})
	var got string
	h := HTTPMiddleware(rec)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = TraceID(r.Context()) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "lb-req-1")
	req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got != spanTC.TraceIDHex() {
		t.Errorf("trace ID = %q, want the active span's %q", got, spanTC.TraceIDHex())
	}
}

func isGeneratedID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, ok := ParseTraceIDHex(id)
	return ok
}

// FuzzExtractHTTPTraceID checks that the trace ID is empty or one of the
// inputs, within the limits, and that a valid X-Trace-Id beats X-Request-Id.
func FuzzExtractHTTPTraceID(f *testing.F) {
	f.Add("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "t-1", "r-1")
	f.Add("", "a b", "\x00")
	f.Add("00-00000000000000000000000000000000-00f067aa0ba902b7-01", strings.Repeat("x", 200), "ok")
	f.Fuzz(func(t *testing.T, traceparent, traceID, requestID string) {
		h := http.Header{}
		h["Traceparent"] = []string{traceparent}
		h["X-Trace-Id"] = []string{traceID}
		h["X-Request-Id"] = []string{requestID}
		got := extractHTTPTraceID(h)
		if got == "" {
			return
		}
		if !traceid.Valid(got) {
			t.Fatalf("result %q is outside the limits", got)
		}
		tp := traceid.ParseTraceparent(strings.TrimSpace(traceparent))
		tid, rid := strings.TrimSpace(traceID), strings.TrimSpace(requestID)
		switch {
		case tp != "":
			if got != tp {
				t.Fatalf("got %q, want traceparent ID %q", got, tp)
			}
		case traceid.Valid(tid):
			if got != tid {
				t.Fatalf("got %q, want X-Trace-Id %q", got, tid)
			}
		default:
			if got != rid {
				t.Fatalf("got %q, want X-Request-Id %q", got, rid)
			}
		}
	})
}

// FuzzExtractTraceIDFromMetadata applies the same property to gRPC metadata.
func FuzzExtractTraceIDFromMetadata(f *testing.F) {
	f.Add("t-1", "r-1")
	f.Add("bad value", strings.Repeat("y", 300))
	f.Fuzz(func(t *testing.T, traceID, requestID string) {
		got := ExtractTraceIDFromMetadata(map[string][]string{
			"x-trace-id":   {traceID},
			"x-request-id": {requestID},
		})
		if got == "" {
			return
		}
		if !traceid.Valid(got) || (got != strings.TrimSpace(traceID) && got != strings.TrimSpace(requestID)) {
			t.Fatalf("result %q is not a valid input value", got)
		}
	})
}

// TestSecureDefaults pins the defaults: request headers do not choose trace
// IDs, responses carry no flush marker, and a notifier needs a signing key or
// an explicit WithoutSigning.
func TestSecureDefaults(t *testing.T) {
	serve := func(o Options) (traceID, marker string) {
		o.Next = slog.DiscardHandler
		rec := New(o)
		h := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			traceID = TraceID(r.Context())
			w.WriteHeader(http.StatusBadGateway)
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-Id", "client-chosen")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return traceID, rr.Header().Get(FlushHeader)
	}

	if id, m := serve(Options{}); id == "client-chosen" || m != "" {
		t.Errorf("defaults: trace ID %q, marker %q; want generated and none", id, m)
	}
	if id, m := serve(Options{TrustRequestTraceIDs: true, EnableFlushMarker: true}); id != "client-chosen" || m != "http_502" {
		t.Errorf("opted in: trace ID %q, marker %q", id, m)
	}

	grpcID := func(o Options) string {
		o.Next = slog.DiscardHandler
		var id string
		ctx := WithIncomingMetadata(context.Background(), map[string][]string{"x-request-id": {"client-chosen"}})
		custom := func(context.Context) string { return "custom-chosen" }
		for _, extract := range []GRPCMetadataExtractor{nil, custom} {
			_, _ = InvokeGRPCUnary(ctx, New(o), "/svc/M", extract, nil, func(ctx context.Context, _ any) (any, error) {
				id += TraceID(ctx) + " "
				return nil, nil
			})
		}
		return id
	}
	if id := grpcID(Options{}); strings.Contains(id, "chosen") {
		t.Errorf("gRPC defaults took a client trace ID: %q", id)
	}
	if id := grpcID(Options{TrustRequestTraceIDs: true}); id != "client-chosen custom-chosen " {
		t.Errorf("gRPC opted in: %q", id)
	}

	rec := New(Options{Next: slog.DiscardHandler})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("StartNotifier without a signing key did not panic")
			}
		}()
		rec.StartNotifier(context.Background(), nopNotifier{})
	}()
	rec.StartNotifier(context.Background(), nopNotifier{}, WithoutSigning())()
}

type nopNotifier struct{}

func (nopNotifier) Publish(context.Context, []byte) error { return nil }
func (nopNotifier) Subscribe(ctx context.Context, _ func([]byte)) error {
	<-ctx.Done()
	return nil
}

func TestStopNotifierClearsSigningKeys(t *testing.T) {
	primary := []byte("0123456789abcdef0123456789abcdef")
	secondary := []byte("fedcba9876543210fedcba9876543210")
	origPrimary := string(primary)
	origSecondary := string(secondary)

	rec := New(Options{Next: slog.DiscardHandler})
	stop := rec.StartNotifier(context.Background(), nopNotifier{}, WithSigningKey(primary, secondary))
	hub := rec.state.hub.Load()
	if hub == nil || len(hub.keys) != 2 {
		t.Fatalf("expected 2 signing keys on hub, got %v", hub)
	}
	stop()

	for i, k := range hub.keys {
		for j, b := range k {
			if b != 0 {
				t.Fatalf("hub.keys[%d][%d] = %d, want 0 after stop", i, j, b)
			}
		}
	}
	if string(primary) != origPrimary || string(secondary) != origSecondary {
		t.Fatal("stop modified caller key slices")
	}
}

func TestSharedSigningKeyOptionIsolatedAcrossNotifiers(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	origKey := string(key)
	opt := WithSigningKey(key)

	// Case 1: calling StartNotifier twice on the same recorder with the same
	// option stops the first hub without clearing the second hub's key.
	rec1 := New(Options{Next: slog.DiscardHandler})
	rec1.StartNotifier(context.Background(), nopNotifier{}, opt)
	firstHub := rec1.state.hub.Load()
	stop1 := rec1.StartNotifier(context.Background(), nopNotifier{}, opt)
	secondHub := rec1.state.hub.Load()
	for i, b := range firstHub.keys[0] {
		if b != 0 {
			t.Fatalf("first hub key byte %d = %d, want 0", i, b)
		}
	}
	if string(secondHub.keys[0]) != origKey {
		t.Fatalf("second hub key after restart = %q, want %q", secondHub.keys[0], origKey)
	}

	// Case 2: two recorders share the same option; stopping one leaves the
	// other's key intact.
	rec2 := New(Options{Next: slog.DiscardHandler})
	stop2 := rec2.StartNotifier(context.Background(), nopNotifier{}, opt)
	defer stop2()
	otherHub := rec2.state.hub.Load()

	stop1()
	if string(otherHub.keys[0]) != origKey {
		t.Fatalf("other recorder hub key after stop1 = %q, want %q", otherHub.keys[0], origKey)
	}
}

// lineBuffer collects JSON log lines.
type lineBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lineBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if l == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

// stepClock returns a clock that moves forward an hour on every call, so
// every open scope is past InFlightAfter at the next sweep.
func stepClock() func() time.Time {
	var n atomic.Int64
	return func() time.Time { return time.Unix(0, 0).Add(time.Duration(n.Add(1)) * time.Hour) }
}

func inFlightRecorder(out io.Writer, opts Options) *Recorder {
	opts.Next = slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})
	opts.BufferLeveler = slog.LevelDebug
	opts.InFlightAfter = time.Hour
	opts.Now = stepClock()
	return New(opts)
}

func TestInFlightWritesHungRequest(t *testing.T) {
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{MaxPerScope: 1 << 10})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "t-hung", Method: "GET", Path: "/slow"})
	log.DebugContext(ctx, "big", "pad", strings.Repeat("x", 2000))
	log.DebugContext(ctx, "one")
	log.DebugContext(ctx, "two")
	rec.state.sweepInFlight()

	lines := out.lines(t)
	if len(lines) != 3 {
		t.Fatalf("got %d lines after first sweep, want 3: %v", len(lines), lines)
	}
	head := lines[0]
	if head["msg"] != "request still running" || head["level"] != "WARN" || head["flightrec.in_flight"] != true ||
		head["flightrec.flush_reason"] != "slow_request" || head["path"] != "/slow" || head["duration"] == nil {
		t.Errorf("first line %v", head)
	}
	if lines[1]["msg"] != "one" || lines[1]["flightrec.truncated"] != true || lines[2]["msg"] != "two" {
		t.Errorf("records %v", lines[1:])
	}
	for _, l := range lines[1:] {
		if l["flightrec.in_flight"] != true || l["flightrec.flush_reason"] != "slow_request" {
			t.Errorf("record not tagged: %v", l)
		}
	}

	log.DebugContext(ctx, "three")
	rec.state.sweepInFlight()
	log.DebugContext(ctx, "four")
	sc.End(ctx, 200)

	lines = out.lines(t)[3:]
	if len(lines) != 3 || lines[0]["msg"] != "three" || lines[0]["flightrec.in_flight"] != true ||
		lines[1]["msg"] != "four" || lines[1]["flightrec.in_flight"] != nil || lines[1]["flightrec.truncated"] != nil {
		t.Errorf("later lines %v", lines)
	}
	if end := lines[len(lines)-1]; end["msg"] != "request completed" || end["status"] != float64(200) ||
		end["flightrec.flush_reason"] != "slow_request" || end["duration"] == nil || end["path"] != "/slow" {
		t.Errorf("closing line %v", end)
	}
	st := rec.Stats()
	if st.ScopesWrittenInFlight != 1 || st.ScopesFlushed != 1 || st.RecordsFlushed != 4 || st.BufferedBytes != 0 {
		t.Errorf("stats %+v", st)
	}
}

func TestInFlightKeepsTriggerReason(t *testing.T) {
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "t-err"})
	log.DebugContext(ctx, "before")
	log.ErrorContext(ctx, "failed")
	rec.state.sweepInFlight()
	sc.End(ctx, 200)
	lines := out.lines(t)
	if len(lines) != 4 || lines[1]["msg"] != "request still running" || lines[1]["flightrec.flush_reason"] != "error_log" ||
		lines[2]["msg"] != "before" || lines[2]["flightrec.flush_reason"] != "error_log" || lines[3]["msg"] != "request completed" {
		t.Errorf("lines %v", lines)
	}
}

func TestInFlightExemptions(t *testing.T) {
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{SlowAfter: time.Minute})
	log := slog.New(rec)

	ctx1, long := StartScope(context.Background(), rec, ScopeMeta{TraceID: "t-long"})
	LongRunning(ctx1)
	log.DebugContext(ctx1, "sse event")
	err := InvokeGRPCStream(context.Background(), rec, "/svc/Watch", nil, func(ctx context.Context) error {
		log.DebugContext(ctx, "stream message")
		rec.state.sweepInFlight()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.state.sweepInFlight()
	long.End(ctx1, 200)

	for _, l := range out.lines(t) {
		if l["flightrec.in_flight"] != nil || l["msg"] == "sse event" {
			t.Errorf("exempt scope wrote %v", l)
		}
	}
	if st := rec.Stats(); st.ScopesWrittenInFlight != 0 || st.ScopesFlushed != 1 {
		// The gRPC stream still flushes at its end for SlowAfter; LongRunning does not.
		t.Errorf("stats %+v", st)
	}
}

func TestInFlightAfterRaisedToSlowAfter(t *testing.T) {
	rec := New(Options{SlowAfter: time.Minute, InFlightAfter: time.Second})
	if got := rec.state.opts.InFlightAfter; got != time.Minute {
		t.Errorf("InFlightAfter = %v, want 1m", got)
	}
}

func TestInFlightTimerStops(t *testing.T) {
	rec := New(Options{Next: slog.DiscardHandler, BufferLeveler: slog.LevelDebug, InFlightAfter: 20 * time.Millisecond})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	log.DebugContext(ctx, "x")
	deadline := time.Now().Add(5 * time.Second)
	for rec.Stats().ScopesWrittenInFlight != 1 {
		if time.Now().After(deadline) {
			t.Fatal("timer did not write the scope")
		}
		time.Sleep(5 * time.Millisecond)
	}
	sc.End(ctx, 200)
	deadline = time.Now().Add(5 * time.Second)
	for {
		rec.state.listMu.Lock()
		stopped := rec.state.inFlightTimer == nil
		rec.state.listMu.Unlock()
		if stopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sweep timer still armed with no scopes")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx, sc = StartScope(context.Background(), rec, ScopeMeta{})
	log.DebugContext(ctx, "y")
	rec.state.listMu.Lock()
	armed := rec.state.inFlightTimer != nil
	rec.state.listMu.Unlock()
	sc.End(ctx, 200)
	if !armed {
		t.Error("sweep timer not rearmed by a new scope")
	}
}

func TestInFlightConcurrentWritesInOrder(t *testing.T) {
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{})
	log := slog.New(rec)
	const scopes, records = 50, 40
	done := make(chan struct{})
	var sweeps sync.WaitGroup
	sweeps.Add(1)
	go func() {
		defer sweeps.Done()
		for {
			select {
			case <-done:
				return
			default:
				rec.state.sweepInFlight()
			}
		}
	}()
	var wg sync.WaitGroup
	for i := range scopes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "t-" + strconv.Itoa(i)})
			for j := range records {
				log.DebugContext(ctx, "r", "seq", j)
				if j == records/2 {
					time.Sleep(time.Millisecond)
				}
			}
			sc.End(ctx, 200)
		}()
	}
	wg.Wait()
	close(done)
	sweeps.Wait()
	if st := rec.Stats(); st.ScopesWrittenInFlight == 0 {
		t.Fatal("no scope was written in flight")
	}

	next := map[string]int{}
	for _, l := range out.lines(t) {
		if l["msg"] != "r" {
			continue
		}
		tid := l["flightrec.trace_id"].(string)
		if seq := int(l["seq"].(float64)); seq != next[tid] {
			t.Fatalf("trace %s: record %d written after %d", tid, seq, next[tid]-1)
		}
		next[tid]++
	}
	for tid, n := range next {
		if n != records {
			t.Errorf("trace %s: %d of %d records written", tid, n, records)
		}
	}
}

func TestInFlightEndReportsOutcome(t *testing.T) {
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "t-504"})
	log.DebugContext(ctx, "waiting on bank")
	rec.state.sweepInFlight()
	sc.End(ctx, 504)
	lines := out.lines(t)
	end := lines[len(lines)-1]
	if len(lines) != 3 || end["msg"] != "request completed" || end["status"] != float64(504) {
		t.Errorf("lines %v", lines)
	}
}

func TestHTTPPanicAfterInFlightReportsResponseStatus(t *testing.T) {
	for _, tt := range []struct {
		name  string
		write func(http.ResponseWriter)
		want  int
	}{
		{"explicit", func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, http.StatusNotFound},
		{"implicit", func(w http.ResponseWriter) { _, _ = io.WriteString(w, "partial response") }, http.StatusOK},
		{"unwritten", func(http.ResponseWriter) {}, http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out lineBuffer
			rec := inFlightRecorder(&out, Options{})
			log := slog.New(rec)
			handler := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				log.DebugContext(r.Context(), "detail")
				tt.write(w)
				rec.state.sweepInFlight()
				panic("handler panic")
			}))
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
			}()
			if recovered != "handler panic" {
				t.Errorf("recovered %v, want handler panic", recovered)
			}
			lines := out.lines(t)
			if len(lines) != 3 {
				t.Fatalf("want three log records, got %v", lines)
			}
			end := lines[2]
			if end["msg"] != "request completed" || end["status"] != float64(tt.want) ||
				end["flightrec.flush_reason"] != "slow_request" {
				t.Errorf("closing line = %v, want status %d and original slow_request reason", end, tt.want)
			}
		})
	}
}

func TestHTTPReadFromBeforeInFlightPanic(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
		want   int
	}{
		{name: "empty copy", want: http.StatusInternalServerError},
		{name: "empty copy then explicit status", status: http.StatusNotFound, want: http.StatusNotFound},
		{name: "nonempty copy", body: "partial response", want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out lineBuffer
			rec := inFlightRecorder(&out, Options{})
			logger := slog.New(rec)
			handler := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				logger.DebugContext(r.Context(), "detail")
				if _, ok := w.(io.ReaderFrom); !ok {
					t.Error("response writer must support ReaderFrom")
				}
				// A LimitReader has no WriteTo, so io.Copy calls the writer's ReadFrom.
				if n, err := io.Copy(w, io.LimitReader(strings.NewReader(tc.body), int64(len(tc.body))+1)); err != nil || n != int64(len(tc.body)) {
					t.Errorf("copy = %d, %v; want %d, nil", n, err, len(tc.body))
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				rec.state.sweepInFlight()
				panic("handler panic")
			}))
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() {
					if recovered := recover(); recovered != "handler panic" {
						t.Errorf("recovered %v, want handler panic", recovered)
					}
					w.WriteHeader(http.StatusInternalServerError)
				}()
				handler.ServeHTTP(w, r)
			}))
			// Recovery after a committed status attempts a second WriteHeader.
			server.Config.ErrorLog = log.New(io.Discard, "", 0)
			server.Start()
			defer server.Close()

			response, err := server.Client().Get(server.URL + "/panic")
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != tc.want {
				t.Errorf("response status = %d, want %d", response.StatusCode, tc.want)
			}

			lines := out.lines(t)
			if len(lines) != 3 {
				t.Fatalf("want three log records, got %v", lines)
			}
			end := lines[2]
			if end["msg"] != "request completed" || end["status"] != float64(tc.want) ||
				end["flightrec.flush_reason"] != "slow_request" {
				t.Errorf("closing line = %v, want status %d and original slow_request reason", end, tc.want)
			}
		})
	}
}

// blockingHandler blocks every Handle until release is closed.
type blockingHandler struct {
	slog.Handler
	release chan struct{}
	calls   atomic.Int64
}

func (h *blockingHandler) Handle(ctx context.Context, r slog.Record) error {
	h.calls.Add(1)
	<-h.release
	return nil
}

func TestInFlightSweepsDoNotPileUp(t *testing.T) {
	h := &blockingHandler{Handler: slog.DiscardHandler, release: make(chan struct{})}
	rec := New(Options{Next: h, BufferLeveler: slog.LevelDebug, InFlightAfter: 10 * time.Millisecond})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	log.DebugContext(ctx, "first")
	deadline := time.Now().Add(5 * time.Second)
	for h.calls.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no sweep reached Next")
		}
		time.Sleep(time.Millisecond)
	}
	log.DebugContext(ctx, "second") // relinks the scope while the sweep is blocked
	before := runtime.NumGoroutine()
	time.Sleep(200 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Errorf("goroutines grew from %d to %d behind a blocked Next", before, after)
	}
	close(h.release)
	sc.End(ctx, 200)
}

func TestInFlightSurvivesPanickingNext(t *testing.T) {
	rec := inFlightRecorder(io.Discard, Options{})
	rec.state.baseNext = panicHandler{}
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	log.DebugContext(ctx, "x")
	log.DebugContext(ctx, "y")
	rec.state.sweepInFlight() // must not panic
	if st := rec.Stats(); st.InFlightWriteErrors != 3 || st.BufferedBytes != 0 {
		// The still-running line and both records, each counted.
		t.Errorf("stats %+v", st)
	}
	rec.state.baseNext = slog.DiscardHandler
	sc.End(ctx, 200)
}

type panicObserver struct{}

func (panicObserver) OnScopeStart(context.Context, *Scope, string) {}

func (panicObserver) OnScopeTrigger(*Scope, string, string) { panic("observer failed") }

func (panicObserver) OnScopeEnd(*Scope, string, bool, string) {}

func TestInFlightSurvivesPanickingObserver(t *testing.T) {
	rec := inFlightRecorder(io.Discard, Options{})
	rec.AttachObserver(panicObserver{})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	log.DebugContext(ctx, "x")
	rec.state.sweepInFlight() // must not panic
	if st := rec.Stats(); st.InFlightWriteErrors != 1 {
		t.Errorf("stats %+v", st)
	}
	sc.End(ctx, 200)
}

type panicHandler struct{ slog.Handler }

func (panicHandler) Handle(context.Context, slog.Record) error { panic("sink failed") }

func TestInFlightKeepsOldTraceIDAsAlias(t *testing.T) {
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	generated := sc.TraceID()
	log.DebugContext(ctx, "before")
	rec.state.sweepInFlight()
	const span = "4bf92f3577b34da6a3ce929d0e0e4736"
	if _, ok := sc.AdoptGeneratedTraceID(span); !ok {
		t.Fatal("trace ID not adopted")
	}
	log.DebugContext(ctx, "after")
	sc.End(ctx, 200)
	lines := out.lines(t)
	last := lines[len(lines)-2]
	if last["msg"] != "after" || last["flightrec.trace_id"] != span || last["flightrec.request_id"] != generated {
		t.Errorf("record after adoption %v", last)
	}
}

func TestInFlightSkipsHijackedConnections(t *testing.T) {
	rec := inFlightRecorder(io.Discard, Options{})
	log := slog.New(rec)
	srv := httptest.NewServer(HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		log.DebugContext(r.Context(), "websocket frame")
		rec.state.sweepInFlight()
	})))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	srv.Close()
	if st := rec.Stats(); st.ScopesWrittenInFlight != 0 {
		t.Errorf("hijacked connection written in flight: %+v", st)
	}
}

func TestInFlightExemptAfterCollection(t *testing.T) {
	// LongRunning or Hijack can run after the sweep collected the scope but
	// before it is written.
	var out lineBuffer
	rec := inFlightRecorder(&out, Options{})
	log := slog.New(rec)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	log.DebugContext(ctx, "event")
	LongRunning(ctx)
	sc.writeInFlight(rec.state.now())
	if st := rec.Stats(); st.ScopesWrittenInFlight != 0 {
		t.Errorf("scope exempted after collection was written: %+v", st)
	}
	if triggered, _ := sc.TriggerState(); triggered {
		t.Error("scope exempted after collection was triggered")
	}
	sc.End(ctx, 200)
}

// manualClock is a clock that moves only when the test sets it.
type manualClock struct{ ns atomic.Int64 }

func (c *manualClock) now() time.Time         { return time.Unix(0, c.ns.Load()) }
func (c *manualClock) add(d time.Duration)    { c.ns.Add(int64(d)) }
func (c *manualClock) opts(o Options) Options { o.Now = c.now; return o }

func TestSlowFlushCapInBurst(t *testing.T) {
	var out lineBuffer
	var clk manualClock
	rec := New(clk.opts(Options{
		Next:                    slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}),
		BufferLeveler:           slog.LevelDebug,
		SlowAfter:               time.Second,
		MaxSlowFlushesPerSecond: 5,
	}))
	log := slog.New(rec)
	type open struct {
		ctx context.Context
		sc  *Scope
	}
	var slow, failed []open
	for i := range 50 {
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "slow-" + strconv.Itoa(i)})
		log.DebugContext(ctx, "detail")
		slow = append(slow, open{ctx, sc})
	}
	for i := range 10 {
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "err-" + strconv.Itoa(i)})
		log.DebugContext(ctx, "detail")
		failed = append(failed, open{ctx, sc})
	}
	// An empty slow scope writes nothing and must not use a token.
	emptyCtx, empty := StartScope(context.Background(), rec, ScopeMeta{TraceID: "empty"})
	// A slow scope refused at the response that then fails is still kept.
	lateCtx, late := StartScope(context.Background(), rec, ScopeMeta{TraceID: "late"})
	log.DebugContext(lateCtx, "detail")

	clk.add(2 * time.Second)
	empty.End(emptyCtx, 200)
	for _, o := range slow {
		o.sc.End(o.ctx, 200)
	}
	late.triggerIfSlow()
	log.ErrorContext(lateCtx, "then it failed")
	late.End(lateCtx, 200)
	for _, o := range failed {
		o.sc.End(o.ctx, 503)
	}

	var flushed, skipped int
	reasons := map[string]int{}
	for _, l := range out.lines(t) {
		if l["msg"] == "detail" {
			reasons[l["flightrec.flush_reason"].(string)]++
		}
		if l["msg"] == "request completed" && l["flightrec.flush_skipped"] == "slow_request" {
			skipped++
		}
	}
	flushed = reasons["slow_request"]
	if flushed != 5 || skipped != 45 || reasons["http_503"] != 10 || reasons["error_log"] != 1 {
		t.Errorf("slow flushed %d, skipped %d, reasons %v", flushed, skipped, reasons)
	}
	if st := rec.Stats(); st.SlowFlushesSkipped != 45 || st.ScopesFlushed != 5+10+1+1 {
		t.Errorf("stats %+v", st)
	}

	clk.add(time.Second)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "after"})
	log.DebugContext(ctx, "detail")
	Flush(ctx, "slow_request") // explicit: never capped
	clk.add(2 * time.Second)
	sc.End(ctx, 200)
	if st := rec.Stats(); st.SlowFlushesSkipped != 45 {
		t.Errorf("explicit flush counted as skipped: %+v", st)
	}
}

func TestSlowFlushCapRetriesInFlight(t *testing.T) {
	var out lineBuffer
	var clk manualClock
	rec := New(clk.opts(Options{
		Next:                    slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}),
		BufferLeveler:           slog.LevelDebug,
		InFlightAfter:           time.Minute,
		MaxSlowFlushesPerSecond: 1,
	}))
	log := slog.New(rec)
	ctxA, a := StartScope(context.Background(), rec, ScopeMeta{TraceID: "a"})
	ctxB, b := StartScope(context.Background(), rec, ScopeMeta{TraceID: "b"})
	log.DebugContext(ctxA, "a1")
	log.DebugContext(ctxB, "b1")
	clk.add(2 * time.Minute)
	rec.state.sweepInFlight()
	rec.state.sweepInFlight()
	if st := rec.Stats(); st.ScopesWrittenInFlight != 1 {
		t.Fatalf("after burst: %+v", st)
	}
	clk.add(time.Second)
	rec.state.sweepInFlight()
	if st := rec.Stats(); st.ScopesWrittenInFlight != 2 || st.SlowFlushesSkipped != 0 {
		t.Errorf("hung request not written after the burst: %+v", st)
	}
	a.End(ctxA, 200)
	b.End(ctxB, 200)
	for _, l := range out.lines(t) {
		if l["msg"] == "request completed" && l["flightrec.flush_reason"] == nil {
			t.Errorf("written scope ended as healthy: %v", l)
		}
	}
}

func capRecorder(out io.Writer, clk *manualClock, o Options) *Recorder {
	o.Next = slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})
	o.BufferLeveler = slog.LevelDebug
	o.MaxSlowFlushesPerSecond = 1
	return New(clk.opts(o))
}

func TestSlowFlushCapEmptyAtResponse(t *testing.T) {
	// A scope with nothing buffered when the response starts must not be
	// triggered without a token and then flush what it logs afterwards.
	var out lineBuffer
	var clk manualClock
	rec := capRecorder(&out, &clk, Options{SlowAfter: time.Second})
	log := slog.New(rec)
	type open struct {
		ctx context.Context
		sc  *Scope
	}
	var all []open
	for i := range 20 {
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "e-" + strconv.Itoa(i)})
		all = append(all, open{ctx, sc})
	}
	clk.add(2 * time.Second)
	for _, o := range all {
		o.sc.triggerIfSlow()
		log.DebugContext(o.ctx, "after headers")
		o.sc.End(o.ctx, 200)
	}
	if st := rec.Stats(); st.ScopesFlushed != 1 || st.SlowFlushesSkipped != 19 {
		t.Errorf("stats %+v", st)
	}
}

func TestSlowFlushCapSweepRefusalNotFinal(t *testing.T) {
	var out lineBuffer
	var clk manualClock
	rec := capRecorder(&out, &clk, Options{SlowAfter: time.Second, InFlightAfter: time.Second})
	log := slog.New(rec)
	ctxA, a := StartScope(context.Background(), rec, ScopeMeta{TraceID: "a"})
	ctxB, b := StartScope(context.Background(), rec, ScopeMeta{TraceID: "b"})
	log.DebugContext(ctxA, "a1")
	log.DebugContext(ctxB, "b1")
	clk.add(2 * time.Second)
	rec.state.sweepInFlight() // one token: one scope written, the other refused
	clk.add(10 * time.Second)
	a.End(ctxA, 200)
	b.End(ctxB, 200)
	if st := rec.Stats(); st.ScopesFlushed != 2 || st.SlowFlushesSkipped != 0 {
		t.Errorf("a sweep refusal stuck at End: %+v", st)
	}
}

func TestSlowFlushCapClockStepsBack(t *testing.T) {
	var clk manualClock
	clk.add(time.Hour)
	rec := capRecorder(io.Discard, &clk, Options{})
	st := rec.state
	if !st.allowSlowFlush() || st.allowSlowFlush() {
		t.Fatal("bucket of 1 not enforced")
	}
	clk.add(-30 * time.Minute)
	if st.allowSlowFlush() {
		t.Fatal("a step back refilled the bucket")
	}
	clk.add(2 * time.Second)
	if !st.allowSlowFlush() {
		t.Error("bucket did not refill after the clock stepped back")
	}
}

func TestSlowFlushCapStaleTimesDoNotRefill(t *testing.T) {
	// Callers decide with times read earlier (one sweep, an End that waited);
	// interleaving them must not credit the same interval twice.
	var clk manualClock
	clk.add(time.Hour)
	rec := capRecorder(io.Discard, &clk, Options{SlowAfter: time.Second, InFlightAfter: time.Second})
	rec.state.opts.MaxSlowFlushesPerSecond = 5
	log := slog.New(rec)
	type open struct {
		ctx context.Context
		sc  *Scope
	}
	var all []open
	for i := range 100 {
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "s-" + strconv.Itoa(i)})
		log.DebugContext(ctx, "detail")
		all = append(all, open{ctx, sc})
	}
	clk.add(2 * time.Second)
	sweepNow := clk.now()
	for i, o := range all {
		if i%2 == 0 {
			o.sc.writeInFlight(sweepNow)
		} else {
			clk.add(time.Millisecond)
			o.sc.End(o.ctx, 200)
		}
	}
	for i, o := range all {
		if i%2 == 0 {
			o.sc.End(o.ctx, 200)
		}
	}
	// 5 in the bucket, plus at most about one more for the 50 ms that passed.
	if st := rec.Stats(); st.ScopesFlushed > 6 {
		t.Errorf("%d slow scopes kept with a cap of 5 per second: %+v", st.ScopesFlushed, st)
	}
}

func TestSlowFlushCapHeaderRefusalThenHang(t *testing.T) {
	// Refused when the response starts, then still running after the burst:
	// the sweep writes it (once a token is free), End does not ask again.
	var out lineBuffer
	var clk manualClock
	rec := capRecorder(&out, &clk, Options{SlowAfter: time.Second, InFlightAfter: time.Second})
	log := slog.New(rec)
	ctxA, a := StartScope(context.Background(), rec, ScopeMeta{TraceID: "a"})
	ctxB, b := StartScope(context.Background(), rec, ScopeMeta{TraceID: "b"})
	ctxC, c := StartScope(context.Background(), rec, ScopeMeta{TraceID: "c"})
	log.DebugContext(ctxA, "a1")
	log.DebugContext(ctxB, "b1")
	log.DebugContext(ctxC, "c1")
	clk.add(2 * time.Second)
	a.triggerIfSlow() // takes the only token
	b.triggerIfSlow() // refused
	c.triggerIfSlow() // refused
	rec.state.sweepInFlight()
	if st := rec.Stats(); st.ScopesWrittenInFlight != 1 {
		t.Fatalf("sweep wrote a refused scope during the burst: %+v", st)
	}

	clk.add(10 * time.Second)
	c.End(ctxC, 200) // finished: End does not ask again
	rec.state.sweepInFlight()
	if st := rec.Stats(); st.ScopesWrittenInFlight != 2 || st.SlowFlushesSkipped != 1 {
		t.Errorf("hung scope not written after the burst: %+v", st)
	}
	a.End(ctxA, 200)
	b.End(ctxB, 200)
	if st := rec.Stats(); st.ScopesFlushed != 2 || st.SlowFlushesSkipped != 1 {
		t.Errorf("stats %+v", st)
	}
}

func TestLargeRecordAfterSmallRecordsRespectsScopeCap(t *testing.T) {
	const limit = 8192
	const small = 40
	for _, size := range []int64{1, limit / 2, limit - 2*entrySlotSize, limit - entrySlotSize, limit - entrySlotSize + 1, limit + 1} {
		t.Run(strconv.FormatInt(size, 10), func(t *testing.T) {
			r := New(Options{MaxPerScope: limit, MaxTotal: 1 << 24, Next: slog.DiscardHandler})
			log := slog.New(r)
			ctx, s := StartScope(t.Context(), r, ScopeMeta{})
			for range small {
				log.DebugContext(ctx, "x")
			}
			msg := strings.Repeat("z", int(size))
			log.DebugContext(ctx, msg)
			st := r.Stats()
			accounted := int64(len(s.buf))*entrySlotSize + s.payloadBytes
			if accounted > limit || accounted != s.bytes || st.BufferedBytes != accounted {
				t.Fatalf("ring + payload = %d, scope = %d, global = %d, limit = %d", accounted, s.bytes, st.BufferedBytes, limit)
			}
			want := size+entrySlotSize <= limit
			if s.count == 0 || (s.buf[(s.head+s.count-1)%len(s.buf)].rec.Message == msg) != want {
				t.Fatalf("unexpected retention for payload of %d bytes", size)
			}
			if drops := uint64(small + 1 - s.count); st.RecordsDroppedPerScopeCap != drops || s.droppedInScope != drops || st.RecordsDroppedTotalCap != 0 {
				t.Fatalf("want %d per-scope drops, got %d locally and %d globally", drops, s.droppedInScope, st.RecordsDroppedPerScopeCap)
			}
			s.End(ctx, 200)
			if got := r.Stats().BufferedBytes; got != 0 {
				t.Fatalf("after End: %d bytes still buffered", got)
			}
		})
	}
}

func TestRingPressureAndRelink(t *testing.T) {
	// A full initial ring leaves room for one small ring, but not another full ring.
	r := New(Options{MaxTotal: int64(initialRingCapacity) * entrySlotSize * 4 / 3, Next: slog.DiscardHandler})
	start := func() (context.Context, *Scope) {
		ctx, s := StartScope(t.Context(), r, ScopeMeta{})
		r.LogAttrs(ctx, slog.LevelDebug, "x")
		return ctx, s
	}
	a, first := start()
	b, second := start()
	if len(first.buf) != initialRingCapacity || len(second.buf) != initialRingCapacity/4 || r.Stats().ScopesEvictedTotalCap != 0 {
		t.Fatalf("slots %d/%d, stats %+v", len(first.buf), len(second.buf), r.Stats())
	}
	c, third := start()
	if first.bytes != 0 || first.inList || !second.inList {
		t.Fatal("oldest scope was not evicted")
	}
	second.End(b, 200)
	third.End(c, 200)
	r.LogAttrs(a, slog.LevelDebug, "again")
	if !first.inList || first != r.state.oldest || len(first.buf) != initialRingCapacity {
		t.Fatal("scope did not rejoin at normal capacity")
	}
	first.End(a, 200)
	if st := r.Stats(); st.BufferedBytes != 0 || st.ActiveScopes != 0 || st.RecordsDroppedTotalCap != 1 || st.RecordsHealthyDropped != 3 {
		t.Fatal(st)
	}
}

func TestLogAttrsAndRingGrowth(t *testing.T) {
	var out lineBuffer
	r := New(Options{Next: slog.NewJSONHandler(&out, &slog.HandlerOptions{AddSource: true})})
	r.LogAttrs(t.Context(), slog.LevelDebug, "disabled outside")
	ctx, sc := StartScope(t.Context(), r, ScopeMeta{TraceID: "one"})
	for i := range 80 {
		r.LogAttrs(ctx, slog.LevelDebug, "detail", slog.Int("step", i))
	}
	r.LogAttrs(ctx, slog.LevelError, "failed")
	sc.End(ctx, 200)
	lines := out.lines(t)
	if len(lines) != 81 || lines[0]["msg"] != "failed" {
		t.Fatalf("got %d lines", len(lines))
	}
	for i, row := range lines[1:] {
		if row["step"] != float64(i) || row["flightrec.trace_id"] != "one" || row["flightrec.flush_reason"] != "error_log" || row["source"] != nil {
			t.Fatalf("step %d: %v", i, row)
		}
	}
	if st := r.Stats(); st.BufferedBytes != 0 || st.RecordsFlushed != 80 || st.RecordsPassedThrough != 1 {
		t.Fatal(st)
	}
}

func TestWrappedRingOrder(t *testing.T) {
	// Start at the last slot so both the partial drain and full growth wrap.
	for _, count := range []int{2, 3} {
		s := Scope{buf: make([]bufferedEntry, 3), head: 2, count: count}
		for i := range count {
			s.buf[(s.head+i)%len(s.buf)].size = int64(i + 1)
		}
		if count == len(s.buf) && !s.tryGrowRingLocked(1, DefaultMaxPerScope) {
			t.Fatal("could not grow wrapped ring")
		}
		entries, _ := s.drainAndReleasePoolLocked()
		if len(entries) != count {
			t.Fatalf("got %d entries, want %d", len(entries), count)
		}
		for i, entry := range entries {
			if entry.size != int64(i+1) {
				t.Fatalf("count %d, entry %d: size %d", count, i, entry.size)
			}
		}
	}
}
