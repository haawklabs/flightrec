// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

package otelflightrec

import (
	"sync"
	"time"
	"unsafe"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/haawklabs/flightrec"
)

const (
	initialSpanRingCap = 16
	spanSlotSize       = int64(unsafe.Sizeof(bufferedSpan{}))
)

var spanRingPool = sync.Pool{
	New: func() any {
		s := make([]bufferedSpan, initialSpanRingCap)
		return &s
	},
}

type bufferedSpan struct {
	span sdktrace.ReadOnlySpan
	size int64
}

type traceBuffer struct {
	traceID    trace.TraceID
	createdAt  time.Time
	lastActive int64 // unix nano, updated under mu

	mu                sync.Mutex
	buf               []bufferedSpan
	head              int
	count             int
	ringBytes         int64
	payloadBytes      int64
	rootSpan          sdktrace.ReadOnlySpan
	rootBytes         int64
	bytes             int64
	openRootSpans     int
	openSpans         int
	rootEnded         bool
	scope             *flightrec.Scope
	scopeEnded        bool
	triggered         bool
	triggerReason     string
	truncated         bool
	evictedByTotalCap bool
	droppedInTrace    uint64
	closed            bool

	// Doubly-linked eviction list pointers guarded by SpanProcessor.listMu.
	prev   *traceBuffer
	next   *traceBuffer
	inList bool
}

func (tb *traceBuffer) shouldFinalizeLocked() bool {
	if tb.closed {
		return false
	}
	if tb.scope != nil && !tb.scopeEnded {
		return false
	}
	if tb.rootEnded && tb.openRootSpans == 0 {
		return true
	}
	if tb.scopeEnded && tb.openSpans == 0 && (tb.count > 0 || tb.rootSpan != nil || tb.droppedInTrace > 0) {
		return true
	}
	return false
}

func (tb *traceBuffer) bufferChildLocked(s sdktrace.ReadOnlySpan, payloadSize, maxPerTrace int64) uint64 {
	if spanSlotSize+payloadSize+tb.rootBytes > maxPerTrace {
		return 1
	}

	var evicted uint64
	if len(tb.buf) == 0 {
		tb.initRingLocked(payloadSize, maxPerTrace)
	} else if tb.count == len(tb.buf) {
		if !tb.tryGrowRingLocked(payloadSize, maxPerTrace) {
			_ = tb.popOldestChildLocked()
			evicted++
		}
	}

	for tb.count > 0 && tb.ringBytes+tb.payloadBytes+tb.rootBytes+payloadSize > maxPerTrace {
		_ = tb.popOldestChildLocked()
		evicted++
	}

	idx := (tb.head + tb.count) % len(tb.buf)
	tb.buf[idx] = bufferedSpan{
		span: s,
		size: payloadSize,
	}
	tb.count++
	tb.payloadBytes += payloadSize
	tb.bytes = tb.ringBytes + tb.payloadBytes + tb.rootBytes
	return evicted
}

func (tb *traceBuffer) initRingLocked(payloadSize, maxPerTrace int64) {
	avail := maxPerTrace - tb.rootBytes
	if int64(initialSpanRingCap)*spanSlotSize+payloadSize <= avail {
		bp := spanRingPool.Get().(*[]bufferedSpan)
		tb.buf = *bp
		tb.ringBytes = int64(len(tb.buf)) * spanSlotSize
		tb.head = 0
		tb.count = 0
		return
	}
	maxSlots := int((avail - payloadSize) / spanSlotSize)
	if maxSlots < 1 {
		maxSlots = 1
	}
	if maxSlots > initialSpanRingCap {
		maxSlots = initialSpanRingCap
	}
	tb.buf = make([]bufferedSpan, maxSlots)
	tb.ringBytes = int64(maxSlots) * spanSlotSize
	tb.head = 0
	tb.count = 0
}

func (tb *traceBuffer) tryGrowRingLocked(payloadSize, maxPerTrace int64) bool {
	avail := maxPerTrace - tb.rootBytes
	curCap := len(tb.buf)
	nextCap := curCap * 2
	if curCap < initialSpanRingCap {
		nextCap = initialSpanRingCap
		if int64(nextCap)*spanSlotSize+tb.payloadBytes+payloadSize > avail {
			nextCap = curCap + 1
		}
	}
	if int64(nextCap)*spanSlotSize+tb.payloadBytes+payloadSize > avail {
		return false
	}

	var nb []bufferedSpan
	if nextCap == initialSpanRingCap {
		bp := spanRingPool.Get().(*[]bufferedSpan)
		nb = *bp
	} else {
		nb = make([]bufferedSpan, nextCap)
	}
	for i := 0; i < tb.count; i++ {
		idx := (tb.head + i) % curCap
		nb[i] = tb.buf[idx]
		tb.buf[idx] = bufferedSpan{}
	}
	releaseSpanRing(tb.buf)
	tb.buf = nb
	tb.head = 0
	tb.ringBytes = int64(len(nb)) * spanSlotSize
	return true
}

func releaseSpanRing(b []bufferedSpan) {
	if len(b) == initialSpanRingCap {
		spanRingPool.Put(&b)
	}
}

func (tb *traceBuffer) popOldestChildLocked() bufferedSpan {
	e := tb.buf[tb.head]
	tb.buf[tb.head] = bufferedSpan{}
	tb.head = (tb.head + 1) % len(tb.buf)
	tb.count--
	if tb.count == 0 {
		tb.head = 0
	}
	tb.payloadBytes -= e.size
	tb.bytes = tb.ringBytes + tb.payloadBytes + tb.rootBytes
	return e
}

func (tb *traceBuffer) clearAndReleaseLocked(clearRoot bool) (droppedChildren int, droppedRoot bool, freedBytes int64) {
	droppedChildren = tb.count
	for i := 0; i < tb.count; i++ {
		idx := (tb.head + i) % len(tb.buf)
		tb.buf[idx] = bufferedSpan{}
	}
	releaseSpanRing(tb.buf)
	tb.buf = nil
	tb.head = 0
	tb.count = 0
	freed := tb.ringBytes + tb.payloadBytes
	tb.ringBytes = 0
	tb.payloadBytes = 0
	if clearRoot && tb.rootSpan != nil {
		droppedRoot = true
		freed += tb.rootBytes
		tb.rootSpan = nil
		tb.rootBytes = 0
	}
	tb.bytes = tb.rootBytes
	return droppedChildren, droppedRoot, freed
}

func (tb *traceBuffer) drainAndReleaseLocked() (children []sdktrace.ReadOnlySpan, root sdktrace.ReadOnlySpan, freedBytes int64) {
	freedBytes = tb.bytes
	if tb.count > 0 {
		children = make([]sdktrace.ReadOnlySpan, tb.count)
		for i := 0; i < tb.count; i++ {
			idx := (tb.head + i) % len(tb.buf)
			children[i] = tb.buf[idx].span
			tb.buf[idx] = bufferedSpan{}
		}
	}
	releaseSpanRing(tb.buf)
	tb.buf = nil
	tb.head = 0
	tb.count = 0
	tb.ringBytes = 0
	tb.payloadBytes = 0
	root = tb.rootSpan
	tb.rootSpan = nil
	tb.rootBytes = 0
	tb.bytes = 0
	return children, root, freedBytes
}

// spanBaseCost is the heap held by one ended span apart from its attributes,
// events and links: the SDK's span struct with its contexts, times and status.
// Measured at about 400 bytes on linux/amd64 with go.opentelemetry.io/otel/sdk
// v1.47.0 (heap growth over 20,000 buffered spans, see
// TestSpanAccountingMatchesHeap) and scaled by pointer size for 32-bit
// platforms, where most of the struct is pointers and words.
const spanBaseCost = 400 * int(unsafe.Sizeof(uintptr(0))) / 8

var (
	attrValueSize = int64(unsafe.Sizeof(attribute.KeyValue{}))
	eventSize     = int64(unsafe.Sizeof(sdktrace.Event{}))
	linkSize      = int64(unsafe.Sizeof(sdktrace.Link{}))
)

// estimateSpanPayloadSize estimates the heap a buffered span keeps alive,
// beyond its slot in the ring.
func estimateSpanPayloadSize(s sdktrace.ReadOnlySpan) int64 {
	sz := int64(spanBaseCost) + int64(len(s.Name())) + int64(len(s.Status().Description))
	for _, a := range s.Attributes() {
		sz += estimateOTelAttrSize(a)
	}
	for _, ev := range s.Events() {
		sz += eventSize + int64(len(ev.Name))
		for _, a := range ev.Attributes {
			sz += estimateOTelAttrSize(a)
		}
	}
	for _, ln := range s.Links() {
		sz += linkSize
		for _, a := range ln.Attributes {
			sz += estimateOTelAttrSize(a)
		}
	}
	return sz
}

// estimateOTelAttrSize counts the attribute.KeyValue itself plus the strings
// and slices it references.
func estimateOTelAttrSize(a attribute.KeyValue) int64 {
	sz := attrValueSize + int64(len(a.Key))
	switch a.Value.Type() {
	case attribute.STRING:
		sz += int64(len(a.Value.AsString()))
	case attribute.STRINGSLICE:
		for _, s := range a.Value.AsStringSlice() {
			sz += int64(len(s)) + 16
		}
	case attribute.BOOLSLICE:
		sz += int64(len(a.Value.AsBoolSlice()))
	case attribute.INT64SLICE:
		sz += 8 * int64(len(a.Value.AsInt64Slice()))
	case attribute.FLOAT64SLICE:
		sz += 8 * int64(len(a.Value.AsFloat64Slice()))
	}
	return sz
}
