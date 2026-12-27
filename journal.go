// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package flightrec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haawklabs/flightrec/internal/journal"
)

// Journal size limits.
const (
	// DefaultJournalSize is the journal file size used without
	// WithJournalSize.
	DefaultJournalSize int64 = 16 << 20
	minJournalSize     int64 = 1 << 20
	maxJournalSize     int64 = 1 << 30
	journalStripes           = 8
)

// ErrJournalUnsupported is returned by StartJournal on platforms without
// shared memory mappings (Windows, for now).
var ErrJournalUnsupported = errors.New("flightrec: journal not supported on this platform")

// ErrJournalRunning is returned by StartJournal when the Recorder already has
// a journal.
var ErrJournalRunning = errors.New("flightrec: journal already running")

// JournalOption configures StartJournal.
type JournalOption interface {
	applyJournal(*journalConfig)
}

type journalConfig struct {
	size int64
}

type journalSizeOption int64

func (o journalSizeOption) applyJournal(c *journalConfig) { c.size = int64(o) }

// WithJournalSize sets the journal file size in bytes: from 1 MiB to 1 GiB,
// rounded up to a multiple of the page size. The default is 16 MiB.
//
// Size it as journaled bytes per second times the longest request you want
// to recover; Stats.JournalOldestAge shows the time span the journal covers.
func WithJournalSize(bytes int64) JournalOption { return journalSizeOption(bytes) }

// journalState is a running journal.
type journalState struct {
	file      *journal.File
	unlock    func() // releases path.lock
	records   atomic.Uint64
	oversized atomic.Uint64 // records too large to journal
}

// maxScratch is the largest encode buffer kept for reuse.
const maxScratch = journal.MaxPayload

var journalScratch = sync.Pool{New: func() any { b := make([]byte, 0, 512); return &b }}

// StartJournal writes the buffered records of every scope to a file at path,
// so that a process killed without warning (SIGKILL, an out-of-memory kill, a
// grace period that ran out) does not lose the records of the requests it was
// handling. Scopes started before StartJournal are not journaled.
//
// Before it starts journaling, StartJournal recovers the journal a killed
// process left at path: for each request that was in flight, it writes the
// buffered records to Next, in order, with their original time, level and
// attributes, tagged flightrec.flush_reason=crash_recovery and
// flightrec.recovered=true, then one "request interrupted by crash" summary.
// Recovery writes each record at least once: a crash during a flush or during
// recovery can write some records again on the next start. Recovered records
// have no source location. Problems found while recovering are counted in
// Stats, never returned. Recovery blocks StartJournal; it reads the old file
// one stripe (an eighth) at a time and decodes only the interrupted requests,
// so it takes well under a second for the default size.
//
// The journal file is created with mode 0600 and written with zeros in full,
// then written to through a shared memory mapping, which the kernel keeps
// when the process dies. A lock file, path.lock, is held while the journal
// runs, so a second process or Recorder using the same path gets an error;
// the lock file is left in place. It does not survive the loss of the
// machine, and it must be on a volume that outlives the process: in
// Kubernetes, an emptyDir volume of the pod.
//
// StartJournal returns an error only when no journal can run: an
// unsupported platform (ErrJournalUnsupported), an invalid size, a journal
// already running on this Recorder (ErrJournalRunning), a path in use by
// another process or Recorder, something other than a journal at path or
// path.recovering (it is never deleted), or a file that cannot be created or
// removed. stop stops journaling, zeros the file and removes it.
// Scopes still open when stop is called are not recovered: call stop after
// the server has drained its requests. The Journal* fields of Stats describe
// the running journal and read zero after stop, except the recovery counters.
func (r *Recorder) StartJournal(path string, opts ...JournalOption) (stop func() error, err error) {
	if !journal.Supported {
		return nil, ErrJournalUnsupported
	}
	cfg := journalConfig{size: DefaultJournalSize}
	for _, o := range opts {
		o.applyJournal(&cfg)
	}
	if cfg.size < minJournalSize || cfg.size > maxJournalSize {
		return nil, fmt.Errorf("flightrec: journal size %d out of range [%d, %d]", cfg.size, minJournalSize, maxJournalSize)
	}
	if page := int64(os.Getpagesize()); cfg.size%page != 0 {
		cfg.size += page - cfg.size%page
	}

	st := r.state
	st.journalMu.Lock()
	defer st.journalMu.Unlock()
	if st.journal.Load() != nil {
		return nil, ErrJournalRunning
	}

	unlock, err := journal.AcquireLock(path + ".lock")
	if err != nil {
		return nil, fmt.Errorf("flightrec: start journal: %w", err)
	}
	if err := st.recoverPending(path); err != nil {
		unlock()
		return nil, err
	}

	// Each stripe needs at least two blocks; small journals get fewer stripes.
	stripes := min(int64(journalStripes), (cfg.size-journal.HeaderSize)/(2*journal.BlockSize))
	host, _ := os.Hostname()
	f, err := journal.Create(path, journal.Header{
		Size:      cfg.size,
		Stripes:   uint32(stripes),
		StartedAt: time.Now().UnixNano(),
		Host:      host,
	})
	if err != nil {
		unlock()
		return nil, fmt.Errorf("flightrec: start journal: %w", err)
	}
	js := &journalState{file: f, unlock: unlock}
	st.journal.Store(js)

	var once sync.Once
	return func() error {
		var err error
		once.Do(func() {
			st.journalMu.Lock()
			defer st.journalMu.Unlock()
			defer unlock()
			st.journal.CompareAndSwap(js, nil)
			err = f.Close(true)
			if rmErr := os.Remove(path); err == nil { //nolint:gosec // G703: the path is the journal path the application configured
				err = rmErr
			}
		})
		return err
	}, nil
}

// journalStart writes a start entry for a new scope if a journal is running.
func (st *recorderState) journalStart(sc *Scope) {
	js := st.journal.Load()
	if js == nil {
		return
	}
	jid := st.journalIDs.Add(1)
	sc.jid.Store(jid)
	sc.journal = js
	st.journalAppendStart(js, sc, jid, sc.meta.TraceID, "")
}

func (st *recorderState) journalAppendStart(js *journalState, sc *Scope, jid uint64, traceID, alias string) {
	bp := journalScratch.Get().(*[]byte)
	b := appendScopeStart((*bp)[:0], scopeStart{start: sc.startTime, traceID: traceID, method: sc.meta.Method, path: sc.meta.Path})
	js.file.Append(jid, journal.KindStart, jid, b)
	if alias != "" {
		b = appendScopeRekey(b[:0], traceID, alias)
		js.file.Append(jid, journal.KindRekey, jid, b)
	}
	putScratch(bp, b)
}

// journalRecord writes a buffered record of sc to its journal under jid, the
// ID current when the record was buffered. If the ID has changed since, the
// record was already written in flight and is not journaled again.
func (st *recorderState) journalRecord(sc *Scope, jid uint64, r *Recorder, rec slog.Record, tc TraceContext) {
	js := sc.journal
	if js == nil || st.journal.Load() != js || sc.jid.Load() != jid {
		return
	}
	bp := journalScratch.Get().(*[]byte)
	b := appendJournalRecord((*bp)[:0], r, rec, tc)
	if len(b) > journal.MaxPayload {
		// Too large for an entry: leave a marker, so recovery can say the
		// scope lost a record, and count the record as dropped.
		js.oversized.Add(1)
		js.file.Append(jid, journal.KindDropped, jid, nil)
	} else if js.file.Append(jid, journal.KindRecord, jid, b) {
		js.records.Add(1)
	}
	putScratch(bp, b)
}

// putScratch returns an encode buffer to the pool unless it grew past what a
// journal entry can hold.
func putScratch(bp *[]byte, b []byte) {
	if cap(b) > maxScratch {
		return
	}
	*bp = b
	journalScratch.Put(bp)
}

// journalEnd writes the end entry of sc: nothing of it needs recovering.
func (st *recorderState) journalEnd(sc *Scope) {
	st.journalEndID(sc, sc.jid.Load())
}

func (st *recorderState) journalEndID(sc *Scope, jid uint64) {
	js := sc.journal
	if js == nil || st.journal.Load() != js {
		return
	}
	js.file.Append(jid, journal.KindEnd, jid, nil)
}

// journalRotate moves sc to a new journal ID after its records were written
// while it runs, and returns the old ID for journalEndID once the write is
// done. Recovery then skips the written records but still reports the
// request if the process is killed. Callers hold sc.mu: a record buffered
// after the drain is journaled under the new ID, and journalRecord skips one
// buffered before it.
func (st *recorderState) journalRotate(sc *Scope) (uint64, bool) {
	js := sc.journal
	if js == nil || st.journal.Load() != js {
		return 0, false
	}
	old := sc.jid.Load()
	jid := st.journalIDs.Add(1)
	sc.jid.Store(jid)
	st.journalAppendStart(js, sc, jid, sc.meta.TraceID, sc.aliasTraceID)
	return old, true
}

// journalRekey records that sc adopted a span's trace ID, so recovery labels
// its records the way a live flush would.
func (st *recorderState) journalRekey(sc *Scope, traceID, alias string) {
	js := sc.journal
	if js == nil || st.journal.Load() != js {
		return
	}
	jid := sc.jid.Load()
	bp := journalScratch.Get().(*[]byte)
	b := appendScopeRekey((*bp)[:0], traceID, alias)
	js.file.Append(jid, journal.KindRekey, jid, b)
	putScratch(bp, b)
}

// journalStats fills the journal fields of s.
func (st *recorderState) journalStats(s *Stats) {
	s.JournalRecoveredScopes = st.journalRecoveredScopes.Load()
	s.JournalRecoveredRecords = st.journalRecoveredRecords.Load()
	s.JournalCorruptEntries = st.journalCorrupt.Load()
	s.JournalDiscardedFiles = st.journalDiscarded.Load()
	s.JournalAbandonedRecoveries = st.journalAbandoned.Load()
	s.JournalRecoveryErrors = st.journalRecoveryErrors.Load()
	js := st.journal.Load()
	if js == nil {
		return
	}
	ws := js.file.Stats()
	s.JournalRecordsWritten = js.records.Load()
	s.JournalBytesWritten = ws.Bytes
	s.JournalWraps = ws.Wraps
	s.JournalDropped = ws.Dropped + js.oversized.Load()
	s.JournalFaults = ws.Faults
	if oldest := js.file.OldestBlockTime(); oldest > 0 {
		s.JournalOldestAge = time.Since(time.Unix(0, oldest)) // the writer stamps blocks with the wall clock
	}
}

// maxRecoveryAttempts is how many times a journal file is recovered before it
// is abandoned, so a crash during recovery cannot become a crash loop.
const maxRecoveryAttempts = 3

// flushReasonCrashRecovery is the flush reason of recovered records.
const flushReasonCrashRecovery = "crash_recovery"

// recoverPending recovers the journal files a previous process left at path,
// and leaves path free for a new journal. The caller holds the lock file.
//
// A file at path.recovering is from a recovery that did not finish; it is
// retried first. A file at path is then moved to path.recovering before it is
// recovered, so a crash during recovery leaves it there for the next start,
// which counts the attempt. If it cannot be moved, it is recovered in place;
// the attempt counter is in the file itself.
//
// It returns an error only when a file that is not a journal is in the way,
// or a recovered file cannot be removed: deleting it is not ours to do, and
// leaving it would block every later recovery.
func (st *recorderState) recoverPending(path string) error {
	recovering := path + ".recovering"
	if err := st.recoverFile(recovering); err != nil {
		return err
	}
	switch journal.Classify(path) {
	case journal.ClassMissing:
		return nil
	case journal.ClassJournal:
		if os.Rename(path, recovering) == nil { //nolint:gosec // G703: the path is the journal path the application configured
			return st.recoverFile(recovering)
		}
	}
	return st.recoverFile(path)
}

// recoverFile recovers the journal file at path, if there is one, then zeros
// and removes it.
func (st *recorderState) recoverFile(path string) error {
	switch journal.Classify(path) {
	case journal.ClassMissing:
		return nil
	case journal.ClassSymlink:
		st.journalDiscarded.Add(1)
	case journal.ClassDead:
		// Creation or zeroing was cut short: nothing to recover.
	case journal.ClassJournal:
		st.recoverJournal(path)
	default:
		return fmt.Errorf("flightrec: start journal: %s is in the way and is not a journal file; remove it", path)
	}
	if err := journal.Discard(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("flightrec: start journal: remove %s: %w", path, err)
	}
	return nil
}

// recoveredScope is one interrupted scope read from a journal.
type recoveredScope struct {
	id      uint64
	start   scopeStart
	started bool   // the start entry survived
	dropped int    // records too large to journal
	rekeyed string // trace ID adopted after the start, if any
	alias   string // header ID kept as an alias by that adoption
	records []journalRecord
}

// first returns the time the scope is ordered by: its start, or its oldest
// surviving record when the start entry was overwritten.
func (sc *recoveredScope) first() time.Time {
	if sc.started || len(sc.records) == 0 {
		return sc.start.start
	}
	return sc.records[0].time
}

// recoverJournal writes the scopes left open in the journal file at path to
// Next. Problems are counted, never returned: recovery must not stop the
// service from starting.
//
// The file is read one stripe at a time. A scope's entries all sit in one
// stripe, in the order they were written, so a first pass over a stripe finds
// the scopes that ended and a second decodes only the others: memory stays at
// one stripe plus the interrupted scopes.
func (st *recorderState) recoverJournal(path string) {
	r, err := journal.OpenRecovering(path, maxJournalSize)
	if err != nil {
		st.journalDiscarded.Add(1)
		return
	}
	defer func() { _ = r.Close() }()
	attempts, err := r.IncrementAttempts()
	if err != nil {
		st.journalDiscarded.Add(1)
		return
	}
	if attempts > maxRecoveryAttempts {
		st.journalAbandoned.Add(1)
		return
	}

	// The old file's header gives its size and layout, so a changed
	// WithJournalSize does not lose it.
	h := r.Header
	var open []*recoveredScope
	var buf []byte
	for s := 0; s < int(h.Stripes); s++ {
		ended := map[uint64]struct{}{}
		var rs journal.ReadStats
		buf, rs, err = r.Stripe(s, buf, func(e journal.Entry) {
			if e.Kind == journal.KindEnd {
				ended[e.Scope] = struct{}{}
			}
		})
		if err != nil {
			st.journalCorrupt.Add(1)
			continue
		}
		st.journalCorrupt.Add(uint64(rs.Invalid))

		scopes := map[uint64]*recoveredScope{}
		journal.WalkStripe(h, buf, s, func(e journal.Entry) {
			if _, done := ended[e.Scope]; done {
				return
			}
			sc := scopes[e.Scope]
			if sc == nil {
				sc = &recoveredScope{id: e.Scope}
				scopes[e.Scope] = sc
				open = append(open, sc)
			}
			switch e.Kind {
			case journal.KindStart:
				s, err := decodeScopeStart(e.Payload)
				if err != nil {
					st.journalCorrupt.Add(1)
					return
				}
				sc.start, sc.started = s, true
			case journal.KindDropped:
				sc.dropped++
			case journal.KindRekey:
				tid, alias, err := decodeScopeRekey(e.Payload)
				if err != nil {
					st.journalCorrupt.Add(1)
					return
				}
				sc.rekeyed, sc.alias = tid, alias
			case journal.KindRecord:
				jr, err := decodeJournalRecord(e.Payload)
				if err != nil {
					st.journalCorrupt.Add(1)
					return
				}
				sc.records = append(sc.records, jr)
			}
		})
	}

	// Within a scope, records stay in the order they were journaled, which is
	// the order a flush writes them.
	slices.SortFunc(open, func(a, b *recoveredScope) int {
		return cmp.Or(a.first().Compare(b.first()), cmp.Compare(a.id, b.id))
	})
	for _, sc := range open {
		st.recoverScope(sc, h.Host, time.Unix(0, h.StartedAt))
	}
}

// recoverScope writes the records of one interrupted scope to Next, then its
// summary.
func (st *recorderState) recoverScope(sc *recoveredScope, host string, processStart time.Time) {
	traceID := sc.start.traceID
	if sc.rekeyed != "" {
		traceID = sc.rekeyed // adopted a span's trace after it started
	}
	if traceID == "" {
		// The start entry was overwritten: take the trace from a record.
		for _, jr := range sc.records {
			if jr.traceCtx.HasTraceID() {
				traceID = jr.traceCtx.TraceIDHex()
				break
			}
		}
	}
	scopeTrace, hasScopeTrace := ParseTraceIDHex(traceID)
	recovered := []slog.Attr{
		slog.Bool("flightrec.recovered", true),
		slog.String("flightrec.recovered_host", host),
		slog.Time("flightrec.recovered_process_start", processStart),
	}
	if traceID == "" {
		// Nothing else tells apart the records of scopes without a trace.
		recovered = append(recovered, slog.Uint64("flightrec.recovered_scope", sc.id))
	}
	if sc.alias != "" {
		recovered = append(recovered, slog.String("flightrec.request_id", sc.alias))
	}

	written := 0
	for i, jr := range sc.records {
		rec := slog.NewRecord(jr.time, jr.level, jr.message, 0)
		rec.AddAttrs(jr.attrs...)
		r := &Recorder{state: st, rootAttrs: jr.rootAttrs, frames: jr.frames}
		tc := jr.traceCtx
		if !tc.HasTraceID() && hasScopeTrace {
			tc.TraceID = scopeTrace
		}
		out := r.buildOutputRecord(rec, traceID, tc.SpanIDHex(), flushReasonCrashRecovery, false, 0)
		if i == 0 && (!sc.started || sc.dropped > 0) {
			// The oldest records were overwritten, or some were too large
			// to journal.
			out.AddAttrs(slog.Bool("flightrec.truncated", true))
			if sc.dropped > 0 {
				out.AddAttrs(slog.Int("flightrec.dropped_records", sc.dropped))
			}
		}
		out.AddAttrs(recovered...)
		if st.handleRecovered(st.injectTraceContext(context.Background(), tc), out) {
			written++
		}
	}
	st.journalRecoveredRecords.Add(uint64(written))
	st.journalRecoveredScopes.Add(1)

	summary := slog.NewRecord(st.now(), slog.LevelError, "request interrupted by crash", 0)
	if traceID != "" {
		summary.AddAttrs(slog.String("flightrec.trace_id", traceID))
	}
	summary.AddAttrs(
		slog.String("flightrec.flush_reason", flushReasonCrashRecovery),
		slog.Int("flightrec.recovered_records", len(sc.records)),
	)
	if sc.start.method != "" {
		summary.AddAttrs(slog.String("method", sc.start.method))
	}
	if sc.start.path != "" {
		summary.AddAttrs(slog.String("path", sc.start.path))
	}
	if sc.started {
		summary.AddAttrs(slog.Time("start", sc.start.start))
	}
	if !sc.started || sc.dropped > 0 {
		summary.AddAttrs(slog.Bool("flightrec.truncated", true))
	}
	if sc.dropped > 0 {
		summary.AddAttrs(slog.Int("flightrec.dropped_records", sc.dropped))
	}
	summary.AddAttrs(recovered...)
	ctx := context.Background()
	if hasScopeTrace {
		ctx = st.injectTraceContext(ctx, TraceContext{TraceID: scopeTrace})
	}
	st.handleRecovered(ctx, summary)
}

// handleRecovered writes a recovered record to Next and reports whether it
// was written. A panic in Next is recovered: one bad record must not cost the
// rest of the journal, which is deleted after recovery.
func (st *recorderState) handleRecovered(ctx context.Context, rec slog.Record) (ok bool) {
	defer func() {
		if recover() != nil {
			st.journalRecoveryErrors.Add(1)
			ok = false
		}
	}()
	if err := st.baseNext.Handle(ctx, rec); err != nil {
		st.journalRecoveryErrors.Add(1)
		return false
	}
	return true
}
