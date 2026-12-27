// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package async

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/haawklabs/flightrec"
)

type sink func([]byte) (int, error)

func (f sink) Write(p []byte) (int, error) { return f(p) }

func TestBackpressure(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var buf bytes.Buffer
	w, err := New(sink(func(p []byte) (int, error) {
		if buf.Len() == 0 {
			close(entered)
			<-release
		}
		return buf.Write(p)
	}), 2, 5)
	if err != nil {
		t.Fatal(err)
	}
	b := []byte("abc")
	if n, err := w.Write(b); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	<-entered
	b[0] = 'x'
	if _, err := w.Write(b); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("d")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("e")); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	if s := w.Stats(); s != (Stats{PendingBytes: 4, PendingWrites: 2, Dropped: 2}) {
		t.Fatal(s)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(w.Shutdown(ctx), context.Canceled) {
		t.Fatal("shutdown failed to time out")
	}
	if _, err := w.Write(b); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	close(release)
	if err := w.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "abcd" || w.Stats() != (Stats{Dropped: 2}) {
		t.Fatal(buf.String(), w.Stats())
	}
}

func TestSinkFailure(t *testing.T) {
	if _, err := New(io.Discard, 0, 1); err == nil {
		t.Fatal("accepted zero limit")
	}
	w, err := New(sink(func(p []byte) (int, error) {
		if p[0] == 'x' {
			panic("bad sink")
		}
		return 0, nil
	}), 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("s"))
	_, _ = w.Write([]byte("x"))
	if err := w.Shutdown(t.Context()); !errors.Is(err, io.ErrShortWrite) || w.Stats().Failed != 2 {
		t.Fatal(err, w.Stats())
	}
}

func TestConcurrentShutdown(t *testing.T) {
	w, err := New(io.Discard, 8, 64)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 100 {
				_, _ = w.Write([]byte("x"))
			}
		})
	}
	for range 2 {
		wg.Go(func() {
			if err := w.Shutdown(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if w.Stats().PendingWrites != 0 {
		t.Fatal(w.Stats())
	}
}

func TestRecorderOrder(t *testing.T) {
	var out bytes.Buffer
	w, err := New(&out, 3, 4096)
	if err != nil {
		t.Fatal(err)
	}
	r := flightrec.New(flightrec.Options{Next: slog.NewJSONHandler(w, nil)})
	ctx, s := flightrec.StartScope(t.Context(), r, flightrec.ScopeMeta{})
	log := slog.New(r)
	log.DebugContext(ctx, "detail")
	log.ErrorContext(ctx, "failure")
	s.End(ctx, 500)
	if err := w.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
	if len(lines) != 2 || !bytes.Contains(lines[0], []byte("failure")) || !bytes.Contains(lines[1], []byte("detail")) {
		t.Fatal(out.String())
	}
}
