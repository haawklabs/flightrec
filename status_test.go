// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package flightrec

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// statusRule records the statuses it is asked about and chooses some.
type statusRule struct {
	mu     sync.Mutex
	asked  []int
	metas  []ScopeMeta
	choose func(ScopeMeta, int) bool
}

func (r *statusRule) fn(m ScopeMeta, status int) bool {
	r.mu.Lock()
	r.asked = append(r.asked, status)
	r.metas = append(r.metas, m)
	r.mu.Unlock()
	return r.choose(m, status)
}

func (r *statusRule) want(t *testing.T, statuses ...int) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.asked, statuses) {
		t.Errorf("FlushOnStatus asked about %v, want %v", r.asked, statuses)
	}
}

func is404(_ ScopeMeta, status int) bool { return status == http.StatusNotFound }

// wantReason checks that the records with message msg were written once with
// the given flush reason, or not at all for "".
func wantReason(t *testing.T, out *lineBuffer, msg, reason string) {
	t.Helper()
	var got []string
	for _, l := range out.lines(t) {
		if l["msg"] == msg {
			got = append(got, fmt.Sprint(l["flightrec.flush_reason"]))
		}
	}
	var want []string
	if reason != "" {
		want = []string{reason}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q written with reasons %v, want %v", msg, got, want)
	}
}

func TestFlushOnStatusHTTP(t *testing.T) {
	abort := http.ErrAbortHandler
	boom := errors.New("boom")
	for _, tc := range []struct {
		name, path, reason string
		asked              []int
		choose             func(ScopeMeta, int) bool
		panics             any
		handler            func(w http.ResponseWriter, r *http.Request)
	}{
		{name: "chosen", reason: "http_404", asked: []int{404}, handler: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			w.WriteHeader(200)
		}},
		{
			name: "other path", path: "/wp-login.php", asked: []int{404},
			choose:  func(m ScopeMeta, s int) bool { return s == 404 && strings.HasPrefix(m.Path, "/shop") },
			handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) },
		},
		{name: "nothing written", asked: []int{200}, handler: func(http.ResponseWriter, *http.Request) {}},
		{
			name: "implicit 200", reason: "http_200", asked: []int{200},
			choose:  func(_ ScopeMeta, s int) bool { return s == 200 },
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "x") },
		},
		{name: "5xx", reason: "http_500", handler: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }},
		{name: "earlier Flush", reason: "mine", handler: func(w http.ResponseWriter, r *http.Request) {
			Flush(r.Context(), "mine")
			w.WriteHeader(404)
		}},
		{name: "panic before a status", reason: "panic", panics: boom, handler: func(http.ResponseWriter, *http.Request) { panic(boom) }},
		{name: "panic after a chosen status", reason: "http_404", asked: []int{404}, panics: boom, handler: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			panic(boom)
		}},
		{name: "abort before a status", panics: abort, handler: func(http.ResponseWriter, *http.Request) { panic(abort) }},
		{name: "abort after a chosen status", reason: "http_404", asked: []int{404}, panics: abort, handler: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(404)
			panic(abort)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out lineBuffer
			rule := &statusRule{choose: tc.choose}
			if rule.choose == nil {
				rule.choose = is404
			}
			rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: rule.fn})
			log := slog.New(rec)
			h := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				log.DebugContext(r.Context(), "detail")
				tc.handler(w, r)
			}))
			path := tc.path
			if path == "" {
				path = "/shop"
			}
			var got any
			func() {
				defer func() { got = recover() }()
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
			}()
			if got != tc.panics {
				t.Errorf("panic = %v, want %v", got, tc.panics)
			}
			rule.want(t, tc.asked...)
			wantReason(t, &out, "detail", tc.reason)
			if st := rec.Stats(); st.ActiveScopes != 0 {
				t.Errorf("ActiveScopes = %d", st.ActiveScopes)
			}
		})
	}
}

func TestFlushOnStatusInvalidCode(t *testing.T) {
	for _, code := range []int{99, 1000} {
		var out lineBuffer
		rule := &statusRule{choose: func(ScopeMeta, int) bool { return true }}
		rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: rule.fn})
		h := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			slog.New(rec).DebugContext(r.Context(), "detail")
			w.WriteHeader(code)
		}))
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("WriteHeader(%d) did not panic", code)
				}
			}()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		}()
		rule.want(t)
		wantReason(t, &out, "detail", "panic")
	}
}

// Over a real connection: 103 is not the final status, the client gets the
// marker once, and the calling service keeps its own records.
func TestFlushOnStatusMarkerReachesCaller(t *testing.T) {
	var out, upOut lineBuffer
	rule := &statusRule{choose: is404}
	rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: rule.fn, EnableFlushMarker: true})
	srv := httptest.NewServer(HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.New(rec).DebugContext(r.Context(), "detail")
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusNotFound)
	})))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Values(FlushHeader); resp.StatusCode != 404 || !slices.Equal(got, []string{"explicit_flush"}) {
		t.Errorf("status %d, marker %q", resp.StatusCode, got)
	}
	rule.want(t, 404)
	wantReason(t, &out, "detail", "http_404")

	up := New(Options{Next: slog.NewJSONHandler(&upOut, nil)})
	ctx, sc := StartScope(context.Background(), up, ScopeMeta{})
	slog.New(up).DebugContext(ctx, "caller")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err = (&http.Client{Transport: NewTransport(nil)}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Values(FlushHeader); len(got) != 0 {
		t.Errorf("transport returned the marker %q", got)
	}
	sc.End(ctx, 200)
	wantReason(t, &upOut, "caller", "downstream:explicit_flush")
}

func TestFlushOnStatusHijack(t *testing.T) {
	for _, switching := range []bool{false, true} {
		rule := &statusRule{choose: func(ScopeMeta, int) bool { return false }}
		rec := New(Options{Next: slog.DiscardHandler, FlushOnStatus: rule.fn})
		done := make(chan struct{})
		h := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if switching {
				w.WriteHeader(http.StatusSwitchingProtocols)
			}
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = c.Close()
		}))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			h.ServeHTTP(w, r)
		}))
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		_, _ = io.Copy(io.Discard, bufio.NewReader(c))
		<-done
		_ = c.Close()
		srv.Close()
		if switching {
			rule.want(t, 101)
		} else {
			rule.want(t)
		}
	}
}

func TestFlushOnStatusManualScope(t *testing.T) {
	for _, tc := range []struct {
		status int
		asked  []int
		reason string
	}{{409, []int{409}, "http_409"}, {200, []int{200}, ""}, {0, nil, ""}, {500, nil, "http_500"}} {
		var out lineBuffer
		rule := &statusRule{choose: func(_ ScopeMeta, s int) bool { return s == 409 }}
		rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: rule.fn})
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "a", Method: "JOB", Path: "sync"})
		slog.New(rec).DebugContext(ctx, "detail")
		sc.End(ctx, tc.status)
		sc.End(ctx, tc.status)
		rule.want(t, tc.asked...)
		wantReason(t, &out, "detail", tc.reason)
		if len(rule.metas) > 0 && rule.metas[0] != (ScopeMeta{TraceID: "a", Method: "JOB", Path: "sync"}) {
			t.Errorf("meta = %+v", rule.metas[0])
		}
	}
}

func TestFlushOnStatusPanic(t *testing.T) {
	var out lineBuffer
	rec := New(Options{
		Next:          slog.NewJSONHandler(&out, nil),
		FlushOnStatus: func(ScopeMeta, int) bool { panic("bad rule") },
	})
	w := httptest.NewRecorder()
	HTTPMiddleware(rec)(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	sc.End(ctx, 404)
	st := rec.Stats()
	if w.Code != 404 || st.FlushOnStatusPanics != 2 || st.ActiveScopes != 0 || st.ScopesFlushed != 0 || len(out.lines(t)) != 2 {
		t.Errorf("status %d, %d lines, stats %+v", w.Code, len(out.lines(t)), st)
	}
}

// Another End while the function runs must not drop the records it keeps.
func TestFlushOnStatusConcurrentEnd(t *testing.T) {
	for _, inFlight := range []time.Duration{0, time.Hour} {
		var out lineBuffer
		entered, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		var sc *Scope
		var ctx context.Context
		rec := New(Options{
			Next: slog.NewJSONHandler(&out, nil), InFlightAfter: inFlight,
			FlushOnStatus: func(_ ScopeMeta, status int) bool {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
				}
				sc.End(ctx, 200) // reentrant: returns at once
				return status == 409
			},
		})
		ctx, sc = StartScope(context.Background(), rec, ScopeMeta{TraceID: "a"})
		slog.New(rec).DebugContext(ctx, "detail")
		done := make(chan struct{})
		go func() { defer close(done); sc.End(ctx, 409) }()
		<-entered
		sc.End(ctx, 200)
		close(release)
		<-done
		wantReason(t, &out, "detail", "http_409")
		if ok, reason := sc.TriggerState(); !ok || reason != "http_409" || calls.Load() != 1 {
			t.Errorf("triggered %v %q after %d calls", ok, reason, calls.Load())
		}
		if st := rec.Stats(); st.ActiveScopes != 0 || st.ScopesFlushed != 1 {
			t.Errorf("stats %+v", st)
		}
	}
}

func TestFlushOnStatusFirstReasonWins(t *testing.T) {
	inFlight := func(t *testing.T, out *lineBuffer, rec *Recorder, reason string) {
		t.Helper()
		for _, msg := range []string{"request still running", "detail", "request completed"} {
			wantReason(t, out, msg, reason)
		}
		lines := out.lines(t)
		if got := lines[len(lines)-1]["status"]; got != float64(404) {
			t.Errorf("closing line status %v", got)
		}
		if st := rec.Stats(); st.ScopesWrittenInFlight != 1 || st.ScopesFlushed != 1 || st.RecordsFlushed != 1 || st.ActiveScopes != 0 {
			t.Errorf("stats %+v", st)
		}
	}
	setup := func(o Options) (*lineBuffer, *manualClock, *statusRule, *Recorder, context.Context, *Scope) {
		out, clk, rule := &lineBuffer{}, &manualClock{}, &statusRule{choose: is404}
		o.Next = slog.NewJSONHandler(out, nil)
		o.FlushOnStatus = rule.fn
		rec := New(clk.opts(o))
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: "a"})
		slog.New(rec).DebugContext(ctx, "detail")
		return out, clk, rule, rec, ctx, sc
	}
	t.Run("in-flight write first", func(t *testing.T) {
		out, clk, rule, rec, ctx, sc := setup(Options{InFlightAfter: time.Second})
		clk.add(2 * time.Second)
		rec.state.sweepInFlight()
		sc.End(ctx, 404)
		rule.want(t)
		inFlight(t, out, rec, "slow_request")
	})
	t.Run("status first", func(t *testing.T) {
		out, clk, rule, rec, ctx, sc := setup(Options{InFlightAfter: time.Second})
		sc.flushOnHTTPStatus(404)
		clk.add(2 * time.Second)
		rec.state.sweepInFlight()
		sc.End(ctx, 404)
		rule.want(t, 404)
		inFlight(t, out, rec, "http_404")
	})
	t.Run("in-flight write during the call", func(t *testing.T) {
		out, clk, rule, rec, ctx, sc := setup(Options{InFlightAfter: time.Second})
		rule.choose = func(ScopeMeta, int) bool {
			clk.add(2 * time.Second)
			rec.state.sweepInFlight()
			return true
		}
		sc.End(ctx, 404)
		rule.want(t, 404)
		inFlight(t, out, rec, "slow_request")
	})
	t.Run("slow and chosen takes no slow token", func(t *testing.T) {
		out, clk, _, rec, ctx, sc := setup(Options{SlowAfter: time.Second, MaxSlowFlushesPerSecond: 1})
		clk.add(2 * time.Second)
		sc.End(ctx, 404)
		wantReason(t, out, "detail", "http_404")
		ctx, sc = StartScope(context.Background(), rec, ScopeMeta{TraceID: "b"})
		slog.New(rec).DebugContext(ctx, "next")
		sc.startTime = sc.startTime.Add(-time.Second) // slow, with no time to refill
		sc.End(ctx, 200)
		wantReason(t, out, "next", "slow_request")
	})
	t.Run("slow flush refused, then chosen", func(t *testing.T) {
		out, clk, _, rec, ctx, sc := setup(Options{SlowAfter: time.Second, MaxSlowFlushesPerSecond: 1})
		clk.add(2 * time.Second)
		rec.state.allowSlowFlush() // takes the only token
		sc.triggerIfSlow()
		sc.End(ctx, 404)
		wantReason(t, out, "detail", "http_404")
		if st := rec.Stats(); st.SlowFlushesSkipped != 0 {
			t.Errorf("SlowFlushesSkipped = %d", st.SlowFlushesSkipped)
		}
	})
	t.Run("span error first", func(t *testing.T) {
		out, _, rule, _, ctx, sc := setup(Options{})
		sc.Trigger("span_error")
		sc.End(ctx, 404)
		rule.want(t)
		wantReason(t, out, "detail", "span_error")
	})
	t.Run("remote flush first", func(t *testing.T) {
		out, _, rule, _, ctx, sc := setup(Options{})
		sc.trigger("remote:http_502") // as the notifier does
		sc.End(ctx, 404)
		rule.want(t)
		wantReason(t, out, "detail", "remote:http_502")
	})
	t.Run("remote flush during the call", func(t *testing.T) {
		out, _, rule, _, ctx, sc := setup(Options{})
		rule.choose = func(ScopeMeta, int) bool { sc.trigger("remote:http_502"); return true }
		sc.End(ctx, 404)
		wantReason(t, out, "detail", "remote:http_502")
	})
}

func TestFlushOnStatusRetain(t *testing.T) {
	var out lineBuffer
	rec := New(Options{Next: slog.NewJSONHandler(&out, nil), Retain: time.Minute, FlushOnStatus: is404})
	log := slog.New(rec)
	for id, status := range map[string]int{"kept": 404, "healthy": 200} {
		ctx, sc := StartScope(context.Background(), rec, ScopeMeta{TraceID: id})
		log.DebugContext(ctx, id)
		sc.End(ctx, status)
	}
	wantReason(t, &out, "kept", "http_404")
	wantReason(t, &out, "healthy", "")
	if st := rec.Stats(); st.RetainedScopes != 1 {
		t.Errorf("RetainedScopes = %d", st.RetainedScopes)
	}
	if n := rec.FlushTrace(context.Background(), "kept", "later"); n != 0 {
		t.Errorf("a kept scope was also retained: %d", n)
	}
	if n := rec.FlushTrace(context.Background(), "healthy", "later"); n != 1 {
		t.Errorf("FlushTrace found %d healthy scopes, want 1", n)
	}
	wantReason(t, &out, "healthy", "later")
	wantReason(t, &out, "kept", "http_404")
}

func TestFlushOnStatusNestedAndGRPC(t *testing.T) {
	var out lineBuffer
	rule := &statusRule{choose: is404}
	rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: rule.fn})
	log := slog.New(rec)

	parentCtx, parent := StartScope(context.Background(), rec, ScopeMeta{TraceID: "p"})
	log.DebugContext(parentCtx, "parent")
	childCtx, child := StartScope(parentCtx, rec, ScopeMeta{TraceID: "c"})
	log.DebugContext(childCtx, "child")
	child.End(childCtx, 404)
	parent.End(parentCtx, 200)
	rule.want(t, 404, 200)
	wantReason(t, &out, "child", "http_404")
	wantReason(t, &out, "parent", "")

	HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.DebugContext(r.Context(), "request")
		ctx, sc := StartScope(r.Context(), rec, ScopeMeta{TraceID: "job"})
		log.DebugContext(ctx, "job")
		sc.End(ctx, 200)
		w.WriteHeader(404)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	rule.want(t, 404, 200, 200, 404)
	wantReason(t, &out, "request", "http_404")
	wantReason(t, &out, "job", "")

	for msg, tc := range map[string]struct {
		err    error
		reason string
	}{"ok": {nil, ""}, "client fault": {grpcCode(5), ""}, "server fault": {grpcCode(13), "grpc_error"}} {
		_, _ = InvokeGRPCUnary(context.Background(), rec, "/svc/M", nil, nil, func(ctx context.Context, _ any) (any, error) {
			log.DebugContext(ctx, msg)
			return nil, tc.err
		})
		_ = InvokeGRPCStream(context.Background(), rec, "/svc/S", nil, func(ctx context.Context) error {
			log.DebugContext(ctx, "stream "+msg)
			return tc.err
		})
		wantReason(t, &out, msg, tc.reason)
		wantReason(t, &out, "stream "+msg, tc.reason)
	}
	rule.want(t, 404, 200, 200, 404)
}

// The function sees a trace ID adopted from a span, and observers see the reason.
func TestFlushOnStatusTraceAndObserver(t *testing.T) {
	const span = "4bf92f3577b34da6a3ce929d0e0e4736"
	rule := &statusRule{choose: is404}
	rec := New(Options{Next: slog.DiscardHandler, FlushOnStatus: rule.fn})
	obs := &statusObserver{}
	rec.AttachObserver(obs)
	ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
	if _, ok := sc.AdoptGeneratedTraceID(span); !ok {
		t.Fatal("trace ID not adopted")
	}
	sc.End(ctx, 404)
	if rule.metas[0].TraceID != span || obs.traceID != span || obs.reason != "http_404" {
		t.Errorf("rule saw %q, observer saw %q %q", rule.metas[0].TraceID, obs.traceID, obs.reason)
	}
}

type statusObserver struct{ traceID, reason string }

func (o *statusObserver) OnScopeStart(context.Context, *Scope, string) {}
func (o *statusObserver) OnScopeTrigger(_ *Scope, traceID, reason string) {
	o.traceID, o.reason = traceID, reason
}
func (o *statusObserver) OnScopeEnd(*Scope, string, bool, string) {}

func TestFlushOnStatusStress(t *testing.T) {
	rec := New(Options{Next: slog.DiscardHandler, InFlightAfter: 10 * time.Millisecond, FlushOnStatus: is404})
	log := slog.New(rec)
	h := HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.DebugContext(r.Context(), "detail")
		time.Sleep(11 * time.Millisecond)
		w.WriteHeader(http.StatusNotFound)
	}))
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() { h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)) })
	}
	wg.Wait()
	if st := rec.Stats(); st.ScopesFlushed != 200 || st.RecordsFlushed != 200 || st.ActiveScopes != 0 {
		t.Errorf("stats %+v", st)
	}
}

// An End of an HTTP scope while the function runs must not drop its records.
func TestFlushOnStatusEndDuringHTTPStatus(t *testing.T) {
	for _, reentrant := range []bool{false, true} {
		var out lineBuffer
		var sc *Scope
		var ctx context.Context
		var calls atomic.Int32
		rec := New(Options{
			Next: slog.NewJSONHandler(&out, nil), EnableFlushMarker: true,
			FlushOnStatus: func(_ ScopeMeta, status int) bool {
				calls.Add(1)
				if reentrant {
					sc.End(ctx, 200)
				} else {
					done := make(chan struct{})
					go func() { defer close(done); sc.End(ctx, 200) }()
					<-done
				}
				return status == 404
			},
		})
		w := httptest.NewRecorder()
		HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, sc = r.Context(), ScopeFromContext(r.Context())
			slog.New(rec).DebugContext(ctx, "detail")
			w.WriteHeader(404)
		})).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		wantReason(t, &out, "detail", "http_404")
		wantReason(t, &out, "request completed", "http_404")
		if lines := out.lines(t); lines[len(lines)-1]["status"] != float64(404) {
			t.Errorf("closing line %v", lines[len(lines)-1])
		}
		if got := w.Result().Header.Values(FlushHeader); !slices.Equal(got, []string{"explicit_flush"}) {
			t.Errorf("marker %q", got)
		}
		if st := rec.Stats(); calls.Load() != 1 || st.ScopesFlushed != 1 || st.ActiveScopes != 0 {
			t.Errorf("%d calls, stats %+v", calls.Load(), st)
		}
	}
}

// A chosen request always leaves a line that says which request it was, and an
// observer that panics does not leave its scope open.
func TestFlushOnStatusClosingLine(t *testing.T) {
	var out lineBuffer
	rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: is404})
	HTTPMiddleware(rec)(http.NotFoundHandler()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/shop/shoes", nil))
	lines := out.lines(t)
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1", len(lines))
	}
	l := lines[0]
	if l["msg"] != "request completed" || l["path"] != "/shop/shoes" || l["status"] != float64(404) || l["flightrec.flush_reason"] != "http_404" {
		t.Errorf("line %v", l)
	}
}

type panickingObserver struct{ statusObserver }

func (*panickingObserver) OnScopeTrigger(*Scope, string, string) { panic("observer") }

func TestFlushOnStatusObserverPanic(t *testing.T) {
	for name, run := range map[string]func(*Recorder, *slog.Logger){
		"manual": func(rec *Recorder, log *slog.Logger) {
			ctx, sc := StartScope(context.Background(), rec, ScopeMeta{})
			log.DebugContext(ctx, "detail")
			sc.End(ctx, 200)
		},
		"implicit 200": func(rec *Recorder, log *slog.Logger) {
			HTTPMiddleware(rec)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				log.DebugContext(r.Context(), "detail")
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var out lineBuffer
			rec := New(Options{
				Next: slog.NewJSONHandler(&out, nil), EnableFlushMarker: true,
				FlushOnStatus: func(ScopeMeta, int) bool { return true },
			})
			rec.AttachObserver(&panickingObserver{})
			func() {
				defer func() {
					if recover() == nil {
						t.Error("observer panic swallowed")
					}
				}()
				run(rec, slog.New(rec))
			}()
			wantReason(t, &out, "detail", "http_200")
			wantReason(t, &out, "request completed", "http_200")
			missed := uint64(0)
			if name != "manual" {
				missed = 1
			}
			if st := rec.Stats(); st.ActiveScopes != 0 || st.ScopesFlushed != 1 || st.FlushMarkersSent != 0 || st.FlushMarkersMissed != missed {
				t.Errorf("stats %+v", st)
			}
		})
	}
}

// A trigger that wins while the function runs decides both the reason and
// whether a closing line follows.
func TestFlushOnStatusOtherTriggerWins(t *testing.T) {
	var out lineBuffer
	var sc *Scope
	rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: func(ScopeMeta, int) bool {
		sc.trigger("remote:http_502")
		return true
	}})
	var ctx context.Context
	ctx, sc = StartScope(context.Background(), rec, ScopeMeta{})
	slog.New(rec).DebugContext(ctx, "detail")
	sc.End(ctx, 404)
	wantReason(t, &out, "detail", "remote:http_502")
	if n := len(out.lines(t)); n != 1 {
		t.Errorf("%d lines, want no closing line", n)
	}
}

// grpcCode is an error with a gRPC status, like status.Error.
type grpcCode uint32

func (c grpcCode) Error() string        { return "grpc error" }
func (c grpcCode) GRPCStatus() grpcCode { return c }
func (c grpcCode) Code() uint32         { return uint32(c) }

// An End that arrives while the function runs takes effect after it, whether or
// not the function chose the status.
func TestFlushOnStatusPendingEnd(t *testing.T) {
	for _, choose := range []bool{true, false} {
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var out lineBuffer
		rec := New(Options{Next: slog.NewJSONHandler(&out, nil), FlushOnStatus: func(ScopeMeta, int) bool {
			close(entered)
			<-release
			return choose
		}})
		ctx, sc := startScope(context.Background(), rec, ScopeMeta{}, idGenerated, true)
		slog.New(rec).DebugContext(ctx, "detail")
		go func() { defer close(done); sc.flushOnHTTPStatus(404) }()
		<-entered
		sc.End(ctx, 200)
		close(release)
		<-done
		reason, status, lines := "http_404", 404.0, 2
		if !choose {
			reason, status, lines = "", 200, 1
		}
		got := out.lines(t)
		last := got[len(got)-1]
		if gotReason, _ := last["flightrec.flush_reason"].(string); len(got) != lines || last["status"] != status || gotReason != reason {
			t.Errorf("choose %v: lines %v", choose, got)
		}
		if st := rec.Stats(); st.ActiveScopes != 0 || sc.pendingEnd != nil {
			t.Errorf("stats %+v", st)
		}
	}
}

// Once an End is waiting for the function, a later End cannot get ahead of it.
func TestFlushOnStatusPendingEndKeepsReservation(t *testing.T) {
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var out lineBuffer
	rec := New(Options{Next: slog.NewJSONHandler(&out, nil), InFlightAfter: time.Hour, FlushOnStatus: func(ScopeMeta, int) bool {
		close(entered)
		<-release
		return true
	}})
	ctx, sc := startScope(context.Background(), rec, ScopeMeta{}, idGenerated, true)
	go func() { defer close(done); sc.flushOnHTTPStatus(404) }()
	<-entered
	sc.End(ctx, 200)
	sc.writeMu.Lock() // holds the waiting End just before it closes the scope
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for taken := false; !taken; time.Sleep(time.Millisecond) {
		sc.mu.Lock()
		taken = sc.pendingEnd == nil
		sc.mu.Unlock()
		if time.Now().After(deadline) {
			sc.writeMu.Unlock()
			t.Fatal("the waiting End never ran")
		}
	}
	later := make(chan struct{})
	go func() { defer close(later); sc.End(ctx, 200) }()
	select {
	case <-later:
	case <-time.After(2 * time.Second):
		t.Error("a later End claimed the scope")
	}
	sc.writeMu.Unlock()
	<-done
	<-later
	lines := out.lines(t)
	if len(lines) != 1 || lines[0]["status"] != float64(404) {
		t.Errorf("lines %v", lines)
	}
}

// stallingReader returns 512 bytes, then waits for gate before the rest.
type stallingReader struct {
	gate  chan struct{}
	reads int
}

func (s *stallingReader) Read(p []byte) (int, error) {
	s.reads++
	switch s.reads {
	case 1:
		return copy(p, strings.Repeat("x", 512)), nil
	case 2:
		select {
		case <-s.gate:
		case <-time.After(5 * time.Second):
		}
		return copy(p, "end"), nil
	}
	return 0, io.EOF
}

func TestFlushOnStatusReadFromServer(t *testing.T) {
	gate := make(chan struct{})
	for name, tc := range map[string]struct {
		src    io.Reader
		length string
		then   int
		want   int
		body   int
	}{
		"empty then 404": {src: strings.NewReader(""), then: 404, want: 404},
		"empty":          {src: strings.NewReader(""), want: 200},
		"one byte":       {src: strings.NewReader("x"), want: 200, body: 1},
		"long":           {src: strings.NewReader(strings.Repeat("x", 5000)), want: 200, body: 5000},
		"exact length":   {src: strings.NewReader(strings.Repeat("x", 1000)), length: "1000", want: 200, body: 1000},
		"stalls":         {src: &stallingReader{gate: gate}, want: 200, body: 515},
	} {
		t.Run(name, func(t *testing.T) {
			rule := &statusRule{choose: is404}
			rec := New(Options{Next: slog.DiscardHandler, FlushOnStatus: rule.fn})
			srv := httptest.NewServer(HTTPMiddleware(rec)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.length != "" {
					w.Header().Set("Content-Length", tc.length)
				}
				_, _ = w.(io.ReaderFrom).ReadFrom(tc.src)
				if tc.then != 0 {
					w.WriteHeader(tc.then)
				}
			})))
			defer srv.Close()
			start := time.Now()
			resp, err := http.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			n := 0
			if name == "stalls" {
				n, _ = io.ReadFull(resp.Body, make([]byte, 512))
				if d := time.Since(start); d > 2*time.Second {
					t.Errorf("first bytes took %v", d)
				}
				close(gate)
			}
			rest, err := io.ReadAll(resp.Body)
			if n += len(rest); err != nil || resp.StatusCode != tc.want || n != tc.body {
				t.Errorf("status %d, %d bytes, %v", resp.StatusCode, n, err)
			}
			rule.want(t, tc.want)
			if n := rec.Stats().FlushOnStatusPanics; n != 0 {
				t.Errorf("%d panics in the rule", n)
			}
		})
	}
}
