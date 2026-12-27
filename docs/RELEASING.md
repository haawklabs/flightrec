# Releasing

This repository holds several Go modules, each versioned and tagged on its own:

| Module | Path | Tag format |
| --- | --- | --- |
| Core | `github.com/haawklabs/flightrec` | `vX.Y.Z` |
| gRPC | `github.com/haawklabs/flightrec/grpcflightrec` | `grpcflightrec/vX.Y.Z` |
| OpenTelemetry | `github.com/haawklabs/flightrec/otelflightrec` | `otelflightrec/vX.Y.Z` |
| Redis notifier | `github.com/haawklabs/flightrec/notifier/redisnotifier` | `notifier/redisnotifier/vX.Y.Z` |
| NATS notifier | `github.com/haawklabs/flightrec/notifier/natsnotifier` | `notifier/natsnotifier/vX.Y.Z` |

Tags are protected: once pushed, a tag is never moved or deleted. A broken release is fixed with a new patch version and a `retract` directive.

## Order

The submodules depend on the core module. Their `replace` directives point at the local core for development, but consumers ignore `replace`, so each submodule must `require` a core version that is already tagged.

1. Release the core module first if it changed.
2. In each submodule, `require` that core version and run `go mod tidy`.
3. Release the submodules.

The `Submodules build without replace` CI job builds each submodule against the core version it requires. It must pass on `main` before a submodule is tagged.

## Steps

1. Check that every issue in the milestone is closed or moved to the next one.
   Review open security reports and dependency alerts using the
   [security review guidance](security-review.md). Record affected and fixed
   versions for security fixes without disclosing an unresolved private report.
2. Open a PR titled `chore: release vX.Y.Z` that:
   - renames `## [Unreleased]` in `CHANGELOG.md` to `## [vX.Y.Z] - YYYY-MM-DD`, listing breaking changes first;
   - runs `make sync-demo` after updating the core version to refresh all demo pins and the agent skill, then reviews the diff;
   - regenerates the numbers in `README.md` if the hot path changed.
3. Merge it once CI is green.
4. Tag the merge commit on `main` with an annotated tag and push it:

   ```bash
   git switch main && git pull
   git tag -a vX.Y.Z -m vX.Y.Z
   git push origin vX.Y.Z
   ```

   For a submodule, use `git tag -a grpcflightrec/vX.Y.Z -m grpcflightrec/vX.Y.Z`.

5. Create the GitHub release from the tag. Lead with one concrete problem a user can now solve and one runnable example or command. State which behavior is opt-in and any cost or compatibility caveats. Follow with module versions and the changelog section. For example, the v0.11.0 headline could be “Keep the debug history for an unexpected checkout 404”. Show how to select that path and status with `FlushOnStatus`.
6. Verify that the new release builds with the latest release of every other module, from the module proxy, in an empty module. Put the module you released at `@vX.Y.Z` and the others at `@latest`:

   ```bash
   cd "$(mktemp -d)" && go mod init example.com/check
   m=github.com/haawklabs/flightrec
   go get $m@vX.Y.Z $m/grpcflightrec@latest $m/otelflightrec@latest \
     $m/notifier/redisnotifier@latest $m/notifier/natsnotifier@latest
   printf 'package main\nimport (\n' > main.go
   for p in "" /grpcflightrec /otelflightrec /notifier/redisnotifier /notifier/natsnotifier; do echo "_ \"$m$p\"" >> main.go; done
   printf ')\nfunc main() {}\n' >> main.go
   go build ./...
   ```

7. Check the pinned demo command in the README against the new core version. Refresh the sample output, agent references and replay together if the workload changes. Request the new version on pkg.go.dev so the documentation is indexed.
8. Close the milestone.

## Distribution integrity

Publish source and release assets through GitHub over HTTPS. Install Go modules
with the normal Go proxy and checksum database verification enabled. Do not
disable verification to work around a checksum mismatch; investigate it first.
Do not retrieve checksums over plain HTTP and treat them as trusted verification
data. If publishing a checksum file, deliver it through HTTPS alongside the
release; a checksum alone does not authenticate its publisher.
