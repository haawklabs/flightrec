#!/usr/bin/env bash
# Run from the repository root with bash, jq and Python 3 with PyYAML.
# Exercise the actual workflow script without contacting GitHub.
set -euo pipefail

script=$(python3 -c 'import yaml; print(yaml.safe_load(open(".github/workflows/rerun.yml"))["jobs"]["rerun"]["steps"][0]["run"])')
export GH_REPO=example/repo RUN_ID=123 GH_TOKEN=unused GITHUB_API_URL=https://example.invalid
gh() {
  case "$*" in
    "api "*"actions/runs/123/jobs"*) jq -cn --argjson jobs "$jobs" '[{jobs:$jobs}]' ;;
    "api "*"check-runs/1/annotations") echo "$annotations" ;;
    "api "*"check-runs/2/annotations") echo "$other_annotations" ;;
    "api "*"check-runs/4/annotations") return 1 ;;
    "run rerun 123 --failed") echo RETRY ;;
    *) echo "Unexpected gh arguments: $*" >&2; return 1 ;;
  esac
}
curl() {
  # The workflow passes the output path last.
  printf '2026-12-23T16:30:14Z %s\n' "$log_line" > "${!#}"
}
export -f gh curl
export jobs annotations other_annotations log_line

check() {
  local name=$1 expected=$2 output actual
  shift 2
  jobs=$(printf '%s\n' "$@" | jq -sc 'map({status:"completed",run_attempt:1} + .)')
  output=$(bash -euo pipefail -c "$script")
  actual=$(grep -cx RETRY <<<"$output" || true)
  if [[ $actual != "$expected" ]]; then
    echo "$name: expected $expected retries, got $actual" >&2
    echo "$output" >&2
    exit 1
  fi
  echo "PASS $name"
}

cancelled='{"id":1,"conclusion":"cancelled","runner_id":0,"steps":[]}'
failed='{"id":3,"conclusion":"failure","steps":[{"conclusion":"failure","started_at":"2026-12-23T16:30:13Z","completed_at":"2026-12-23T16:30:15Z"}]}'
annotations='[{"annotation_level":"notice","message":"Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times."}]'
check "capacity notice alone" 0 "$cancelled"
annotations='[{"annotation_level":"failure","message":"The job was not acquired by Runner of type hosted even after multiple attempts"}]'
check "runner unavailable" 1 "$cancelled" '{"conclusion":"success"}' '{"conclusion":"skipped"}'
other=$(jq '.id=2' <<<"$cancelled")
other_annotations=$annotations
check "two unassigned jobs, one retry" 1 "$cancelled" "$other"
other_annotations='[]'
check "another cancellation without evidence" 0 "$cancelled" "$other"
check "annotations unavailable" 0 "$(jq '.id=4' <<<"$cancelled")"
check "runner assigned" 0 "$(jq '.runner_id=42' <<<"$cancelled")"
check "step started" 0 "$(jq '.steps=[{"name":"checkout"}]' <<<"$cancelled")"
check "timeout" 0 "$cancelled" '{"conclusion":"timed_out"}'
check "newer attempt" 0 "$cancelled" '{"conclusion":"success","run_attempt":2}'
check "no failures" 0 '{"conclusion":"success"}'
log_line='Get "https://proxy.golang.org/example": TLS handshake timeout'
check "download failure" 1 "$failed"
check "download and capacity failures" 1 "$failed" "$cancelled"
log_line='FAIL: TestExample'
check "test failure with capacity cancellation" 0 "$cancelled" "$failed"
