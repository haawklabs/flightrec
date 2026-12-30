# Contributing to flightrec

Thanks for your interest in improving flightrec. This guide covers how to propose a change and what a pull request needs before it can be merged.

## Before you start

- **Bugs:** open an issue with the bug report form, including a minimal reproduction.
- **Features:** open an issue with the feature request form first, so the design can be agreed before you write code.
- **Security issues:** do not open a public issue. Follow [SECURITY.md](SECURITY.md).

Issues labeled [`good first issue`](https://github.com/haawklabs/flightrec/labels/good%20first%20issue) are a good place to start.

## Request an assignment

1. Find an open issue or create one if the change has no issue yet.
2. Leave a comment asking to work on it. A short note is enough, such as “Could you assign this to me? I’d like to add a regression test and fix the status handling.”
3. **Wait for a maintainer to assign the issue to you before opening a pull request.** A comment alone does not reserve the issue.

[Browse unassigned issues](https://github.com/haawklabs/flightrec/issues?q=is%3Aissue+is%3Aopen+no%3Aassignee). On open issues, the `assigned` label appears when someone is assigned and disappears when the last assignee leaves. Check GitHub’s **Assignees** field if the label is out of date.

Link one open Flightrec issue in your PR description with `Closes #123`.

- **Missing link or assignment.** We label the PR `needs-assignment` and leave a reminder. You have 48 hours from that comment to get assigned. After that, the next check may close the PR. You can reopen it once assigned. Reopening alone does not restart the clock.
- **Assigned to someone else.** We close the PR immediately unless a maintainer has approved collaboration. Ask on the issue first.
- **Bot accounts.** Unsolicited bot PRs are closed immediately. The project’s Dependabot updates and PRs from [maintainers](../MAINTAINERS.md) are exempt.

Maintainers may decline suspicious requests. Multiple linked issues, closed or external issues, and bursts of submissions get `needs-triage` for human review. Three or more open PRs from one contributor in 24 hours count as a burst. Activity alone never causes closure. Ambiguous links suspend automatic closure while preserving any original reminder deadline.

The check covers new PRs to `main`, including drafts. It runs on PR and issue changes and hourly. Maintainers can apply `assignment-exempt` to a PR before reopening it to allow an exception.

## Ground rules

1. **One promise.** Full debug detail for failed requests, one line for healthy ones. Features that do not serve it wait for a later version.
2. **No dependencies in the core module.** The root package uses only the standard library. Integrations that need a dependency live in their own module, like `grpcflightrec` and `otelflightrec`.
3. **Numbers for performance claims.** A change to the buffering, flushing or pass-through path includes `benchstat` output from before and after.
4. **Race-clean.** All tests pass with `-race`.

## Repository layout

| Path | Contents |
| --- | --- |
| `*.go` at the root | The core module: `Recorder`, scopes, HTTP middleware, notifier hub, journal |
| `internal/journal/` | The crash journal file format, writer and reader |
| `grpcflightrec/`, `otelflightrec/` | gRPC interceptors; OpenTelemetry span processor and log bridge (separate modules) |
| `notifier/` | Notifiers: `memnotifier` (core module), `redisnotifier` and `natsnotifier` (separate modules) |
| `examples/` | Runnable examples, including the volume demo, all run in CI |
| `benchmarks/otelexport/` | otelflightrec benchmarks against a real OTLP exporter (unpublished module) |
| `docs/` | Reference, guides, benchmarks, design and proposals; `docs/media/src` generates the README visuals |

## Development

Requires the two latest Go releases (currently 1.26 and 1.27).

```bash
make test    # every module, with the race detector
make cover   # coverage floors for core and otelflightrec
make lint    # needs golangci-lint v2.15.0
make bench
make demo
```

Keep the core free of external dependencies. Prefer removing unused code to adding abstractions for future options. Explain the use case for any new public API, and test memory limits and failure behavior when changing buffering or delivery.

For benchmark comparisons, run each side with `-count=10` and compare with [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat).

## Pull requests

- Branch from `main` with a name like `fix/short-description` or `feat/short-description`.
- Keep one logical change per PR, closing one issue.
- Title the PR as a [Conventional Commit](https://www.conventionalcommits.org/): `<type>(<scope>): <summary>`, lower case, imperative, no period. Types: `feat`, `fix`, `perf`, `refactor`, `docs`, `test`, `build`, `ci`, `chore`. Scopes: `core`, `http`, `grpc`, `otel`, `notifier`, `deps`. The title becomes the commit message on `main`.
- Fill in the PR template: what and why, the issue it closes, and how it was tested.
- Add an entry of one or two lines under `## [Unreleased]` in `CHANGELOG.md`, unless the change is invisible to users; detail belongs in the PR.
- A bug fix includes a test that fails without the fix.
- For changes to input handling, authentication, logging or file access, follow the [security review checklist](../docs/security-review.md).
- Resolve every review thread before merge. PRs are squash-merged.

## Governance

How decisions are made and reviewed is described in [GOVERNANCE.md](../GOVERNANCE.md); the maintainers are listed in [MAINTAINERS.md](../MAINTAINERS.md).

## Releases

Maintainers follow [RELEASING.md](../docs/RELEASING.md).
