// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Package async decouples a slog handler's encoded writes from a slow sink.
// It is opt-in and lossy. Place it after formatting and redaction. A full
// queue drops new writes, including warnings and errors. Inspect Stats because
// slog ignores handler errors. Do not use it for audit logs or journal delivery.
package async

import (
	"context"
	"errors"
	"io"
	"sync"
)

// ErrFull means the new write would exceed a queue limit.
var ErrFull = errors.New("flightrec: async queue full")

// Stats describes complete writes, not individual records within a write.
type Stats struct {
	PendingWrites int // includes the write currently at the sink
	PendingBytes  int
	Dropped       uint64 // refused because a limit would be exceeded
	Failed        uint64 // accepted but not fully written by the sink
}

// Writer serializes accepted writes in FIFO order on one goroutine.
// Use New to create one. The owner must call Shutdown.
type Writer struct {
	mu       sync.Mutex
	stats    Stats
	limit    int
	queue    chan []byte
	done     chan struct{}
	closed   bool
	firstErr error
}

// New starts a writer. Both limits include the write in progress. maxBytes
// bounds copied payloads, excluding the channel and allocation overhead.
func New(dst io.Writer, maxWrites, maxBytes int) (*Writer, error) {
	if dst == nil || maxWrites < 1 || maxBytes < 1 {
		return nil, errors.New("flightrec: async requires a destination and positive limits")
	}
	w := &Writer{limit: maxBytes, queue: make(chan []byte, maxWrites), done: make(chan struct{})}
	go w.run(dst)
	return w, nil
}

// Write copies p before returning. It never waits for the sink. Success
// indicates acceptance only. Shutdown rejects later writes with io.ErrClosedPipe.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	if len(p) == 0 {
		return 0, nil
	}
	if w.stats.PendingWrites == cap(w.queue) || len(p) > w.limit-w.stats.PendingBytes {
		w.stats.Dropped++
		return 0, ErrFull
	}
	buf := make([]byte, len(p))
	copy(buf, p)
	w.stats.PendingWrites++
	w.stats.PendingBytes += len(p)
	// PendingWrites includes all queued writes, so a slot is available.
	w.queue <- buf
	return len(p), nil
}

// Stats returns a snapshot of backlog and loss counters.
func (w *Writer) Stats() Stats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stats
}

func (w *Writer) run(dst io.Writer) {
	defer close(w.done)
	for p := range w.queue {
		err := write(dst, p)
		w.mu.Lock()
		w.stats.PendingWrites--
		w.stats.PendingBytes -= len(p)
		if err != nil {
			w.stats.Failed++
			if w.firstErr == nil {
				w.firstErr = err
			}
		}
		w.mu.Unlock()
	}
}

func write(dst io.Writer, p []byte) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("flightrec: async sink panicked")
		}
	}()
	n, err := dst.Write(p)
	if err == nil && n != len(p) {
		return io.ErrShortWrite
	}
	return err
}

// Shutdown stops accepting writes and waits for the queue to drain. It
// returns the first sink error. A canceled context ends only the wait, not a
// blocked write. Call Shutdown again to wait. The destination remains open.
func (w *Writer) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return w.firstErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
