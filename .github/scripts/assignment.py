"""Reconcile Flightrec pull requests using GitHub metadata only. Dry run by default."""

import argparse
import json
import re
import subprocess
from collections import Counter
from datetime import datetime, timedelta, timezone
from pathlib import Path

REPO = "haawklabs/flightrec"
ASSIGNED = "assigned"
WAIT = "needs-assignment"
OVERRIDE = "assignment-exempt"
REVIEW = "needs-triage"
MARKER = "<!-- flightrec:awaiting-assignment -->"
NOTICE = f"""{MARKER}
Thanks for contributing to Flightrec! To avoid duplicate work, please link one open Flightrec issue with `Closes #123`, ask for assignment in an issue comment, and wait for a maintainer to assign it to you.

We’ll check again automatically. If you’re still unassigned after 48 hours, we may close this PR. You’re welcome to reopen it once assigned."""
CLOSE = {
    "bot": "Flightrec accepts community pull requests from human accounts only.",
    "taken": "Thanks for offering to help! This issue is assigned to someone else. Please coordinate on the issue before reopening.",
    "expired": "Closing because the issue is still unassigned after 48 hours. Thanks for contributing! Please reopen once a maintainer assigns the issue to you.",
}

QUERY = """
query($number:Int!) {
  repository(owner:"haawklabs",name:"flightrec") {
    pullRequest(number:$number) {
      state baseRefName headRefOid
      author { login __typename ... on Bot { databaseId } ... on User { databaseId } }
      labels(first:100) { nodes {name} pageInfo {hasNextPage} }
      closingIssuesReferences(first:2) {
        nodes {
          number state repository {nameWithOwner}
          assignees(first:100) {nodes {databaseId} pageInfo {hasNextPage}}
        }
      }
    }
  }
}
"""


def api(path, *args):
    cmd = ["gh", "api", path if path == "graphql" else f"repos/{REPO}/{path}", *args]
    output = subprocess.check_output(cmd, text=True)
    return json.loads(output) if output else None


def pages(path):
    return [row for page in api(path, "--paginate", "--slurp") for row in page]


def read_pr(number):
    result = api("graphql", "-f", "query=" + QUERY, "-F", f"number={number}")
    return result["data"]["repository"]["pullRequest"]


def decision(pr, maintainers):
    author = pr["author"]
    if not author:
        return "review"
    if author["__typename"] == "Bot":
        return "allow" if author["databaseId"] == 49699333 else "bot"  # Dependabot
    if author["__typename"] != "User" or not author["databaseId"]:
        return "review"
    if author["login"].lower() in maintainers:
        return "allow"
    refs = pr["closingIssuesReferences"]["nodes"]
    if not refs:
        return "wait"
    if len(refs) != 1 or not refs[0] or refs[0]["repository"]["nameWithOwner"] != REPO:
        return "review"
    issue = refs[0]
    if issue["state"] != "OPEN" or issue["assignees"]["pageInfo"]["hasNextPage"]:
        return "review"
    ids = {user and user["databaseId"] for user in issue["assignees"]["nodes"]}
    if None in ids:
        return "review"
    if author["databaseId"] in ids:
        return "allow"
    return "taken" if ids else "wait"


def sync_issue(issue, apply):
    # This badge is informational. Only GitHub assignees determine ownership.
    if "pull_request" in issue or issue["state"] != "open":
        return
    assigned = bool(issue["assignees"])
    if assigned == any(label["name"] == ASSIGNED for label in issue["labels"]):
        return
    number = issue["number"]
    print(f"#{number} assigned={assigned}")
    if apply:
        if assigned:
            api(f"issues/{number}/labels", "-f", "labels[]=" + ASSIGNED)
        else:
            api(f"issues/{number}/labels/{ASSIGNED}", "-X", "DELETE")


def notices(number):
    comments = pages(f"issues/{number}/comments?per_page=100")
    # GitHub returns comments oldest first. Duplicate reminders cannot extend grace.
    return [c for c in comments
            if c["user"] and c["user"]["id"] == 41898282  # github-actions[bot]
            and c["body"].startswith(MARKER)]


def reconcile(number, maintainers, bursts, now, apply):
    pr = read_pr(number)
    if pr["state"] != "OPEN" or pr["baseRefName"] != "main" or pr["labels"]["pageInfo"]["hasNextPage"]:
        return
    labels = {label["name"] for label in pr["labels"]["nodes"]}
    action = "allow" if OVERRIDE in labels else decision(pr, maintainers)
    author = pr["author"]
    burst = (author and author["__typename"] == "User" and author["databaseId"] in bursts
             and author["login"].lower() not in maintainers and OVERRIDE not in labels)
    prior = notices(number) if action not in CLOSE else []
    if action == "wait" and prior:
        if now - datetime.fromisoformat(prior[0]["created_at"]) >= timedelta(hours=48):
            action = "expired"
    print(f"#{number} {action}" + (" (burst)" if burst else ""))
    if not apply:
        return
    issue = f"issues/{number}"
    if (burst or action == "review") and REVIEW not in labels and action not in CLOSE:
        api(issue + "/labels", "-f", "labels[]=" + REVIEW)
    if action == "review":
        return  # Pause enforcement without resetting the reminder timestamp.
    if action == "wait":
        if WAIT not in labels:
            api(issue + "/labels", "-f", "labels[]=" + WAIT)
        if not prior:
            api(issue + "/comments", "-f", "body=" + NOTICE)
        return
    if action in CLOSE:
        # Refresh after reading the timer. Never close based on a stale event.
        if read_pr(number) != pr:
            return
        api(issue + "/comments", "-f", "body=" + CLOSE[action])
        if read_pr(number) == pr:
            api(f"pulls/{number}", "-X", "PATCH", "-f", "state=closed")
        return
    for comment in prior:
        api(f"issues/comments/{comment['id']}", "-X", "PATCH", "-f",
            "body=The assignment timer is no longer active. Thanks for contributing!")
    if WAIT in labels:
        api(issue + "/labels/" + WAIT, "-X", "DELETE")


def main(apply, since=None):
    now = datetime.now(timezone.utc)
    maintainers = set(re.findall(r"\[@([\w-]+)\]", Path("MAINTAINERS.md").read_text().lower()))
    if not maintainers:
        raise RuntimeError("Cannot identify maintainers")
    started = since or datetime.fromisoformat(api("actions/workflows/assignment.yml")["created_at"])
    pulls = [p for p in pages("pulls?base=main&state=open&per_page=100")
             if datetime.fromisoformat(p["created_at"]) >= started]
    recent = Counter(p["user"]["id"] for p in pulls if p["user"] and
                     now - datetime.fromisoformat(p["created_at"]) < timedelta(days=1))
    bursts = {uid for uid, count in recent.items() if count >= 3}
    failures = []
    for pr in pulls:
        try:
            reconcile(pr["number"], maintainers, bursts, now, apply)
        except (subprocess.CalledProcessError, ValueError, KeyError, TypeError) as error:
            failures.append(pr["number"])
            print(f"#{pr['number']} check failed ({type(error).__name__})")
    for issue in pages("issues?state=open&per_page=100"):
        try:
            sync_issue(issue, apply)
        except (subprocess.CalledProcessError, ValueError, KeyError, TypeError) as error:
            failures.append(issue["number"])
            print(f"#{issue['number']} label sync failed ({type(error).__name__})")
    if failures:
        raise RuntimeError(f"Could not reconcile issues or PRs {failures}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--apply", action="store_true")
    mode.add_argument("--preview-all", action="store_true", help="include pre-policy PRs in a read-only preview")
    args = parser.parse_args()
    main(args.apply, datetime.min.replace(tzinfo=timezone.utc) if args.preview_all else None)
