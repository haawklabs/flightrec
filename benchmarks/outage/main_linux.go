// Copyright 2026 The flightrec Authors
// SPDX-License-Identifier: Apache-2.0

// Command outage measures the effect of a failing dependency on logging.
// Run on Linux with go run ./benchmarks/outage > results.csv.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/haawklabs/flightrec"
)

const (
	requests = 400
	steps    = 20
)

// JSONHandler serializes writes. Each Write contains one JSON line.
type sink struct {
	delay        time.Duration
	lines, bytes int
}

func (s *sink) Write(b []byte) (int, error) {
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	s.lines++
	s.bytes += len(b)
	return len(b), nil
}

func cpuTime() time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		panic(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

func main() {
	fmt.Println("load,trigger,sink_delay_us,fail_pct,mode,p50_us,p99_us,rps,cpu_ms,allocs_per_req,peak_heap_sample_bytes,peak_buffer_sample_bytes,lines,bytes,healthy_drops,scope_drops,total_drops,slow_skips")
	for _, load := range []string{"paced", "burst"} {
		for _, trigger := range []string{"status", "error"} {
			for _, delay := range []time.Duration{0, 100 * time.Microsecond} {
				for _, pct := range []int{0, 1, 10, 100} {
					for _, mode := range []string{"info", "debug", "flightrec"} {
						run(load, trigger, delay, pct, mode)
					}
				}
			}
		}
	}
}

func run(load, trigger string, delay time.Duration, pct int, mode string) {
	dst := &sink{delay: delay}
	level := slog.LevelDebug
	if mode == "info" {
		level = slog.LevelInfo
	}
	next := slog.NewJSONHandler(dst, &slog.HandlerOptions{Level: level})
	log := slog.New(next)
	var rec *flightrec.Recorder
	if mode == "flightrec" {
		rec = flightrec.New(flightrec.Options{Next: next})
		log = slog.New(rec)
	}
	var peakBuffer atomic.Int64
	var latency [requests]time.Duration
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	var epoch time.Time
	for i := range requests {
		ready.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			ready.Done()
			<-start
			due := epoch
			if load == "paced" {
				due = epoch.Add(time.Duration(i) * time.Second / requests)
				time.Sleep(time.Until(due))
			}
			ctx := context.Background()
			var scope *flightrec.Scope
			if rec != nil {
				ctx, scope = flightrec.StartScope(ctx, rec, flightrec.ScopeMeta{TraceID: strconv.Itoa(i + 1)})
			}
			for j := range steps {
				log.DebugContext(ctx, "checkout", "step", j, "sku", "SKU-42")
			}
			status := 200
			if (i*37)%100 < pct {
				if trigger == "error" {
					log.ErrorContext(ctx, "payment failed")
				} else {
					status = 502
				}
			}
			if rec != nil {
				b := rec.Stats().BufferedBytes
				for old := peakBuffer.Load(); b > old && !peakBuffer.CompareAndSwap(old, b); old = peakBuffer.Load() {
				}
				scope.End(ctx, status)
			}
			latency[i] = time.Since(due)
		}()
	}
	ready.Wait()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	stop := make(chan struct{})
	sample := make(chan uint64)
	go func() {
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		var peak uint64
		for {
			select {
			case <-stop:
				sample <- peak
				return
			case <-ticker.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc)
			}
		}
	}()
	cpu := cpuTime()
	epoch = time.Now()
	close(start)
	done.Wait()
	elapsed := time.Since(epoch)
	cpu = cpuTime() - cpu
	close(stop)
	heap := <-sample
	runtime.ReadMemStats(&after)
	heap = max(heap, before.HeapAlloc, after.HeapAlloc)
	slices.Sort(latency[:])
	var st flightrec.Stats
	if rec != nil {
		st = rec.Stats()
	}
	fmt.Printf("%s,%s,%d,%d,%s,%.2f,%.2f,%.1f,%.2f,%.2f,%d,%d,%d,%d,%d,%d,%d,%d\n",
		load, trigger, delay.Microseconds(), pct, mode, float64(latency[requests/2-1])/1e3, float64(latency[requests*99/100-1])/1e3, requests/elapsed.Seconds(), float64(cpu)/1e6, float64(after.Mallocs-before.Mallocs)/requests, heap, peakBuffer.Load(), dst.lines, dst.bytes, st.RecordsHealthyDropped, st.RecordsDroppedPerScopeCap, st.RecordsDroppedTotalCap, st.SlowFlushesSkipped)
}
