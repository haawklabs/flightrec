// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package flightrec

import (
	"log/slog"
	"sync"
)

// Keep only the common sizes. Unusually large or cap-limited rings go
// back to the GC. Pooled slices contain no references to request data.
var ringPools [4]sync.Pool

func ringPool(n int) *sync.Pool {
	switch n {
	case initialRingCapacity / 4:
		return &ringPools[0]
	case initialRingCapacity:
		return &ringPools[1]
	case 2 * initialRingCapacity:
		return &ringPools[2]
	case 4 * initialRingCapacity:
		return &ringPools[3]
	}
	return nil
}

func acquireRing(n int) []bufferedEntry {
	if pool := ringPool(n); pool != nil {
		if p := pool.Get(); p != nil {
			return *p.(*[]bufferedEntry)
		}
	}
	return make([]bufferedEntry, n)
}

type bufferedEntry struct {
	rec      slog.Record
	recorder *Recorder
	size     int64
	traceCtx TraceContext
}

// bufferRecord also returns the journal ID current when rec was buffered,
// for journalRecord.
func (s *Scope) bufferRecord(rec slog.Record, recorder *Recorder, payloadSize int64, tc TraceContext) (bool, uint64) {
	st := s.state
	maxPerScope := st.opts.MaxPerScope

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false, 0
	}

	if entrySlotSize+payloadSize > maxPerScope {
		s.truncated = true
		s.droppedInScope++
		jid := s.jid.Load()
		s.mu.Unlock()
		st.recordsDroppedPerScopeCap.Add(1)
		return true, jid
	}

	prevBytes := s.bytes
	var evictedCount uint64

	if len(s.buf) == 0 {
		s.initRingLocked(payloadSize, maxPerScope)
	} else if s.count == len(s.buf) {
		if !s.tryGrowRingLocked(payloadSize, maxPerScope) {
			_ = s.popOldestLocked()
			evictedCount++
		}
	}

	for s.count > 0 && s.ringBytes+s.payloadBytes+payloadSize > maxPerScope {
		_ = s.popOldestLocked()
		evictedCount++
	}

	// Eviction frees payloads, but the empty ring can still be too large.
	// The one-slot check above guarantees the new record fits a smaller ring.
	if s.count == 0 && s.ringBytes+payloadSize > maxPerScope {
		releaseRingSlice(s.buf)
		s.initRingLocked(payloadSize, maxPerScope)
	}

	if evictedCount > 0 {
		s.truncated = true
		s.droppedInScope += evictedCount
		st.recordsDroppedPerScopeCap.Add(evictedCount)
	}

	idx := (s.head + s.count) % len(s.buf)
	s.buf[idx] = bufferedEntry{
		rec:      rec,
		recorder: recorder,
		size:     payloadSize,
		traceCtx: tc,
	}
	s.count++
	s.payloadBytes += payloadSize
	s.bytes = s.ringBytes + s.payloadBytes
	// Draining and total-cap eviction both reset bytes and unlink under
	// s.mu. Only the next record needs the shared list lock again.
	if prevBytes == 0 {
		st.ensureLinked(s)
	}
	newTotal := st.totalBytes.Add(s.bytes - prevBytes)
	jid := s.jid.Load()
	s.mu.Unlock()

	st.recordsBuffered.Add(1)
	if newTotal > st.opts.MaxTotal {
		st.enforceTotalCap(s)
	}
	return true, jid
}

func (s *Scope) initRingLocked(payloadSize, maxPerScope int64) {
	// Under pressure, spend less of MaxTotal on empty slots. This is a
	// sizing hint only. The same limits and eviction order still apply.
	slots := int64(initialRingCapacity)
	if limit := s.state.opts.MaxTotal; s.state.totalBytes.Load() >= limit-limit/4 {
		slots /= 4
	}
	slots = min(slots, (maxPerScope-payloadSize)/entrySlotSize)
	s.buf = acquireRing(int(slots))
	s.ringBytes = slots * entrySlotSize
	s.head = 0
	s.count = 0
}

func (s *Scope) tryGrowRingLocked(payloadSize, maxPerScope int64) bool {
	curCap := len(s.buf)
	nextCap := curCap * 2
	if curCap < initialRingCapacity {
		nextCap = initialRingCapacity
		if int64(nextCap)*entrySlotSize+s.payloadBytes+payloadSize > maxPerScope {
			nextCap = curCap + 1
		}
	}
	if int64(nextCap)*entrySlotSize+s.payloadBytes+payloadSize > maxPerScope {
		return false
	}

	nb := acquireRing(nextCap)
	for i := 0; i < s.count; i++ {
		idx := (s.head + i) % curCap
		nb[i] = s.buf[idx]
		s.buf[idx] = bufferedEntry{}
	}
	releaseRingSlice(s.buf)
	s.buf = nb
	s.head = 0
	s.ringBytes = int64(len(nb)) * entrySlotSize
	return true
}

func releaseRingSlice(b []bufferedEntry) {
	if pool := ringPool(len(b)); pool != nil {
		pool.Put(&b)
	}
}

func (s *Scope) popOldestLocked() bufferedEntry {
	e := s.buf[s.head]
	s.buf[s.head] = bufferedEntry{}
	s.head = (s.head + 1) % len(s.buf)
	s.count--
	if s.count == 0 {
		s.head = 0
	}
	s.payloadBytes -= e.size
	s.bytes = s.ringBytes + s.payloadBytes
	return e
}

func (s *Scope) clearAndReleasePoolLocked() (droppedCount int, freedBytes int64) {
	droppedCount = s.count
	freedBytes = s.bytes
	for i := 0; i < s.count; i++ {
		idx := (s.head + i) % len(s.buf)
		s.buf[idx] = bufferedEntry{}
	}
	releaseRingSlice(s.buf)
	s.buf = nil
	s.head = 0
	s.count = 0
	s.ringBytes = 0
	s.payloadBytes = 0
	s.bytes = 0
	return droppedCount, freedBytes
}

func (s *Scope) drainAndReleasePoolLocked() ([]bufferedEntry, int64) {
	freed := s.bytes
	if s.count == 0 {
		releaseRingSlice(s.buf)
		s.buf = nil
		s.head = 0
		s.ringBytes = 0
		s.payloadBytes = 0
		s.bytes = 0
		return nil, freed
	}
	out := make([]bufferedEntry, s.count)
	for i := 0; i < s.count; i++ {
		idx := (s.head + i) % len(s.buf)
		out[i] = s.buf[idx]
		s.buf[idx] = bufferedEntry{}
	}
	releaseRingSlice(s.buf)
	s.buf = nil
	s.head = 0
	s.count = 0
	s.ringBytes = 0
	s.payloadBytes = 0
	s.bytes = 0
	return out, freed
}
