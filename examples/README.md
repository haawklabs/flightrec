# Choose a failure to reproduce

From the repository root, use Go 1.26 or later. The examples use synthetic requests. They need no external service.

| Incident | Run | What to look for |
| --- | --- | --- |
| An intermittent 502 | `go run ./examples/incidents` | A warning and an error arrive immediately. The cart and payment steps follow in order. |
| A missing order | Same command, `manual-404` and `chosen-404` | Compare a business decision in the handler with a middleware policy for a specific route. |
| A checkout stalls | Same command, `stalled` | The last two debug steps appear while the handler is still blocked. |
| Two SSE events fail to encode | `go run ./examples/stream` | Each failed event produces its own history before the next one starts. |
| A background job fails | `go run ./examples/worker` | The failed job keeps its invoice history. |
| A worker fails after the gateway responds | `(cd examples/cross-service && go run .)` | The gateway writes the retained records for the same trace. |
| A process dies | `go run ./examples/crash-recovery` | This demo kills its own child server and recovers the in-flight logs on restart. |
| Estimate output volume | `go run ./examples/demo` | Compare 1,000 requests at a 1% failure rate with always-on debug logging. |

## Read the comparison

[Incidents](incidents/main.go) runs each checkout through plain slog at Info, plain slog at Debug and flightrec. Each line identifies when the sink received it. An empty phase prints nothing. At Info the error survives, but the preceding debug steps are missing. At Debug you get those steps for *every* checkout. With flightrec a healthy checkout emits one summary.

The stalled handler waits for a signal. The driver releases it only after the sink gets the last buffered step marked `flightrec.in_flight`. The test checks that those records stay in order and appear only once. The example trusts trace IDs supplied by its own test client. Keep header trust off at a public gateway.

## Long-lived streams

The [stream example](stream/main.go) models the event loop from [discussion #188](https://github.com/orgs/haawklabs/discussions/188). The outer scope owns the trace. Each event gets a child scope after the event arrives. End it inside the loop. A dedicated recorder with healthy summaries disabled keeps successful events quiet. This preserves one event's history. Earlier successful events are discarded.

## Delayed failures

For the [asynchronous checkout](cross-service/README.md), retention sets an upper time limit. Noisy polling can evict a submission sooner. Isolate submissions and polling with separate recorders and matching loggers, then check `RetainedEvicted` under load. See [discussion #189](https://github.com/orgs/haawklabs/discussions/189) for a routed handler and [key rotation](../docs/security.md#notifier-channel) for a rolling deploy.
