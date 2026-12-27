# Benchmarks

Measured on `main` at 010c339 (the code released as v0.3.0) by the [Benchmarks workflow](https://github.com/haawklabs/flightrec/actions/runs/43714183457) on a GitHub Actions runner (AMD EPYC 9V74, 4 vCPU, linux/amd64, Go 1.27.4): 10 alternating runs, benchstat medians. Absolute numbers depend on the machine; the ratios are what carry over. Reproduce locally with:

```bash
go test -bench=. -benchmem -run='^$' . && go run ./examples/demo   # from the repository root
```

Cost of one request that makes 20 log calls with 3 attributes each:

| Path | Time per log call | Allocations per request |
| --- | ---: | ---: |
| Plain slog, debug logging off | 7 ns | 0 |
| **flightrec, healthy request (buffered, then discarded)** | **459 ns** | **4** |
| flightrec, healthy request kept for `Retain` | 545 ns | 8 |
| Plain slog, debug logging on (JSON to `io.Discard`) | 675 ns | 0 |
| flightrec, records at Warn or above (written immediately) | 955 ns | 4 |
| flightrec, failed request (buffered, then written) | 1,195 ns | 4 |

How to read this:

- Against always-on debug logging, a healthy request costs about 32% less CPU and writes one line.
- Against debug logging turned off, buffering is not free. Each buffered call costs about 460 ns, most of it the timestamp and caller lookup that `slog` performs for any enabled record. That is the price of having the detail when a request fails.
- With `slog.TextHandler` the saving is a little larger: plain slog at Debug costs 768 ns per call against 471 ns for a healthy flightrec request, with the same 4 allocations per request ([run](https://github.com/haawklabs/flightrec/actions/runs/50491509362), same runner type, Go 1.27; the JSON pair measured 657 and 465 ns in that run). Buffering does not format records, so its cost hardly depends on the handler.
- Calls with more than 5 attributes allocate once per call, as they do in `slog` itself (24 allocations per request against 20 for plain slog, measured with a child logger and 6 attributes).
- `Retain` copies `slog.Any` values when a request ends. With one struct pointer per call (logged 20 times, encoded once) a retained request takes 13.3 µs against 8.6 µs discarded; many distinct pointers per request cost more.
- With a notifier attached, starting and ending a scope costs roughly 100 to 120 ns more under parallel load (759 ns against 641 ns per minimal request, with about 6% run-to-run noise).

Log volume in the bundled demo, 1,000 requests with 1% failing and 20 debug records each:

| | Lines | Bytes |
| --- | ---: | ---: |
| Plain slog at Debug | 20,010 | 3.69 MB |
| flightrec | 1,200 | 275 KB |

The [end-to-end test of v0.4.0](e2e-report.md) ran three services for 10 minutes at 300 req/s with flat memory (101 to 106 MB per service) and recovered every in-flight request after `kill -9`.

The demo is synthetic: every record is at Debug level, so the reduction (94% of lines, 92.5% of bytes) follows from the 1% failure rate. All 10 failed requests keep their 20 records in order.

## Regression checks

[Benchmarks](../.github/workflows/benchmarks.yml) compares the core paths on
pull requests against the base commit, using six samples per build and
reversing the order on each pair. On pushes to main it runs the full suite
ten times. See the job summary for benchstat and the artifact for raw samples.

A statistically significant increase above 15% in time, allocated bytes or
allocations produces a warning. One or more extra allocations per operation
in the serial buffered or triggered request benchmark fails the comparison
when significant. This is a signal to investigate, not a latency guarantee.
Manual comparisons of arbitrary versions remain informational.

## Tracing with otelflightrec

A trace of one root span and ten child spans, through `BatchSpanProcessor` and the OTLP/HTTP exporter (protobuf, no compression) to a local server. Measured by the Benchmarks workflow on a GitHub Actions runner ([run](https://github.com/haawklabs/flightrec/actions/runs/43732735249): AMD EPYC 7763, 4 vCPU, Go 1.27.4), 10 runs, benchstat medians. CPU is the process's CPU time per trace across all threads, export included; wall time is lower because the exporter runs on other cores:

| Path | CPU per trace | Wall time per trace | Spans exported | Bytes exported |
| --- | ---: | ---: | ---: | ---: |
| Plain OpenTelemetry, every span exported | 79.5 µs | 33.1 µs | 11 | 1,974 |
| **otelflightrec, healthy trace, `HealthyExportRootOnly` (default)** | **34.9 µs** | **20.3 µs** | **1** | **110** |
| otelflightrec, healthy trace, `HealthyExportNone` | 21.5 µs | 15.5 µs | 0 | 0 |
| otelflightrec, failed trace (every span exported) | 99.9 µs | 39.7 µs | 11 | 2,426 |

A healthy trace uses 56% less CPU than exporting it and sends 94% fewer bytes; a failed trace uses 26% more, since its spans are buffered before they are exported and carry the flush attributes. With a share `f` of traces failing, the default policy costs about `35 + 65f` µs against 79.5 µs, so it saves CPU while fewer than about two thirds of traces fail. The baseline exports every span; against head sampling, which drops whole traces at random, the saving is smaller, but sampling also drops the traces that fail.

Against a no-op exporter, which measures the processor alone, flightrec adds 3 to 4 µs per trace ([run](https://github.com/haawklabs/flightrec/actions/runs/43732004424): 6.2 µs plain, 9.5 µs healthy, 10.4 µs failed); that work pays for itself only when export is real. Reproduce with `cd benchmarks/otelexport && go test -bench=. -benchmem -run='^$'`.

## What happens during an outage?

At a 1% error rate, flightrec wrote 480 lines for 400 requests. At 100% it wrote the same 8,400 lines as always-on debug logging and **more bytes**. The extra trace IDs and flush reasons matter when the messages themselves are short.

These are the paced runs with a fast sink and one error log on each failure. Each request makes 20 debug calls. Plain slog at Info keeps only the errors.

| Failures | Info lines | Debug lines | flightrec lines | Debug bytes | flightrec bytes |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0% | 0 | 8,000 | 400 | 835,070 | 70,245 |
| 1% | 4 | 8,004 | 480 | 835,407 | 83,449 |
| 10% | 40 | 8,040 | 1,200 | 838,585 | 202,233 |
| 100% | 400 | 8,400 | 8,400 | 869,450 | 1,389,973 |

**The sink can dominate latency.** In the simultaneous burst with a slow sink and failures triggered by status alone, flightrec's p99 rose from 396 ms at 1% failures to 8.77 s at 100%. Always-on debug logging took 8.40 s and 8.31 s respectively. Plain Info emitted nothing in that scenario, including for 502s. No capacity drops occurred in these runs. Provision for peak output and test your own sink. The slow-request rate limit does not cap error or 5xx flushes.

### Reproduce the measurements

On Linux, from the repository root, run the [outage driver](../benchmarks/outage/main_linux.go). Allow several minutes for the deliberately slow cases.

```bash
GOMAXPROCS=4 go run ./benchmarks/outage > /tmp/flightrec-outage.csv
```

[All 96 measurements](../benchmarks/outage/results.csv) were taken once per configuration on Linux/amd64, Intel Xeon 2.80 GHz, Go 1.27.4, four Go processors, driver commit `ec8e9cb` on core `00b6d43`. This is a synthetic comparison of logging paths, with no HTTP server or external log service. It is not a production latency forecast.

- Each run starts 400 goroutines at a barrier. Paced arrivals are scheduled at 400/s for one second. Burst arrivals share one start time. Failure positions are deterministic. Failures either end the scope with status 502 or log an error and end with status 200.
- Each mode uses a JSON handler and a counting writer. The slow writer requests a 100 µs sleep on every serialized write. Actual sleeps can be much longer due to scheduling. Plain slog receives the same debug and error calls without scope metadata.
- Latency runs from scheduled arrival through completion, including scheduling delay, sink contention and the flightrec stats sample. Throughput includes draining the backlog. CPU is process user plus system time. Allocation counts are process deltas after preparing workers, including sampling overhead.
- Heap is sampled every 2 ms and at the boundaries. Active buffer bytes are sampled before each scope ends. Both are observed maxima and can miss short peaks. Healthy discards, capacity drops and skipped slow flushes have separate columns. No slow threshold is configured.
