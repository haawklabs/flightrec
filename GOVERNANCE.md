# Governance

flightrec is owned by the [haawklabs](https://github.com/haawklabs) GitHub organization and run by the maintainers listed in [MAINTAINERS.md](MAINTAINERS.md).

## Decisions

- Changes are proposed as issues and pull requests. Features start with an issue so the design is agreed before code is written; larger designs are written up in [docs/proposals](docs/proposals).
- The maintainers decide by consensus. With a single maintainer, that maintainer decides, and explains the decision in the issue or pull request.
- Decisions follow the ground rules in [CONTRIBUTING.md](.github/CONTRIBUTING.md#ground-rules): one promise, no dependencies in the core module, numbers for performance claims.

## Review policy

- Every change reaches `main` through a pull request.
- A pull request merges only when CI passes and every review thread is resolved. Pull requests are squash-merged.
- Every pull request, including a maintainer's own, needs an approving review from someone with write access other than its author. A new push dismisses earlier approvals, and the latest push must be approved by someone other than the person who pushed it.
- Releases follow [RELEASING.md](docs/RELEASING.md). Tags are never moved or deleted.

## Security response

- Vulnerabilities are reported privately as described in [SECURITY.md](.github/SECURITY.md). Receipt is acknowledged within 2 working days, and a remediation timeline follows triage.
- Fixes are released for the latest minor release of each module and published with a GitHub security advisory.

## Maintainers

A contributor with a record of sustained, good-quality contributions can be invited to become a maintainer by the existing maintainers. A maintainer who steps down is removed from [MAINTAINERS.md](MAINTAINERS.md).

If the maintainers become unavailable, the haawklabs organization, which owns the repository, will either appoint a successor maintainer or archive the repository, announcing the change in the README and a pinned issue before it takes effect.

## Changes to this document

Changes to this document are made by pull request and approved by the maintainers.
