# Security review

Use this checklist when changing trust boundaries, authentication, logging or
file access. It supports review; completing it does not certify a change as safe.

- Identify which inputs a client or another process can control. Validate their
  size and format before allocating memory or triggering work.
- Keep privileges and exposed information to the minimum required. Request trace
  IDs and flush markers remain opt-in on public services.
- Fail closed when authentication fails. Use the standard cryptographic library
  and compare MACs with `hmac.Equal`. Review message encoding, key rotation and
  replay behavior separately from the choice of algorithm.
- Check every path that stores or emits logs, including retained values and crash
  journals. Confirm where redaction applies and document any earlier copies.
- Treat paths and files as untrusted. Preserve ownership, type and permission
  checks; consider links and races between checking and opening a file.
- Bound memory, queues and work caused by remote inputs. Test limits, malformed
  inputs and concurrent access, including failure and cleanup paths.
- Keep configuration understandable and safe by default. Document security
  tradeoffs where callers must opt into weaker behavior.
- Add regression tests for the relevant failure cases and run the existing race,
  fuzz, lint and vulnerability checks as applicable.

For background, see the [OpenSSF Secure Software Development Fundamentals
course](https://openssf.org/training/courses/) and
[CWE](https://cwe.mitre.org/). Maintainers should review the principles rather than
treat this checklist as evidence of personal training or expertise.

## Dependency and credential checks

The Security workflow scans fetched Git history with Gitleaks on pull requests,
pushes to main, and daily. It also runs govulncheck daily and on manual dispatch
across the library, integration, example and benchmark modules. CI separately
checks library modules when code changes.

To scan locally with the same Gitleaks version:

```sh
go install github.com/zricethezav/gitleaks/v8@v8.30.1
gitleaks git --redact=100 --no-banner --log-opts=--all
```

Use a full clone with current remote refs. `--all` covers available refs, not
deleted or unreachable objects or content hosted outside Git. Review GitHub
secret-scanning and Dependabot alerts as well. A clean scan is evidence from a
specific tool and date, not proof that no credential or vulnerability exists.

If a credential is exposed, revoke or rotate it first. Removing it from the
current source does not revoke copies in Git history, forks or logs. Do not paste
the credential into a public issue or scan artifact.

For a vulnerability, record the report or advisory date, affected versions,
severity, reachability, mitigation and fixed release in the private report or
advisory. Prioritize critical findings immediately and track them through release.
Review outstanding findings before each release. A response-time policy or a
passing scan does not establish the project's historical remediation times.
