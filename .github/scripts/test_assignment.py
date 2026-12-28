"""Offline fixtures for the issue assignment workflow."""

import subprocess
import unittest
from datetime import datetime, timedelta, timezone
from unittest.mock import call, patch

import assignment as policy

NOW = datetime(2026, 1, 5, tzinfo=timezone.utc)
START = "2026-01-01T00:00:00Z"


def connection(*items):
    return {"nodes": list(items), "pageInfo": {"hasNextPage": False}}


def sample(*owners, labels=()):
    issue = {"number": 42, "state": "OPEN", "repository": {"nameWithOwner": policy.REPO},
             "assignees": connection(*({"databaseId": uid} for uid in owners))}
    return {"state": "OPEN", "baseRefName": "main", "createdAt": START, "headRefOid": "abc",
            "author": {"login": "guest", "__typename": "User", "databaseId": 7},
            "labels": connection(*({"name": label} for label in labels)),
            "closingIssuesReferences": connection(issue)}


def warning(hours=48, user=41898282):
    return {"user": {"id": user}, "id": 55, "body": policy.NOTICE,
            "created_at": (NOW - timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")}


class Policy(unittest.TestCase):
    def run_check(self, pr, comments=(), refresh=None, bursts=(), apply=True):
        with patch.object(policy, "read_pr", side_effect=refresh or [pr] * 3), \
                patch.object(policy, "pages", return_value=comments), \
                patch.object(policy, "api") as write:
            policy.reconcile(12, {"maintainer"}, bursts, NOW, apply)
            return write.call_args_list

    def test_issue_badge(self):
        empty = {"number": 42, "state": "open", "labels": [], "assignees": []}
        claimed = dict(empty, assignees=[{"id": 7}, {"id": 8}])
        labeled = dict(claimed, labels=[{"name": "assigned"}, {"name": "bug"}])
        with patch.object(policy, "api") as write:
            policy.sync_issue(empty, True)
            policy.sync_issue(dict(claimed, pull_request={}), True)
            policy.sync_issue(dict(claimed, state="closed"), True)
            policy.sync_issue(claimed, False)
            policy.sync_issue(dict(labeled, assignees=[{"id": 8}]), True)
            write.assert_not_called()
            policy.sync_issue(claimed, True)
            policy.sync_issue(dict(labeled, assignees=[]), True)
            self.assertEqual(write.call_args_list, [
                call("issues/42/labels", "-f", "labels[]=assigned"),
                call("issues/42/labels/assigned", "-X", "DELETE")])

    def test_ownership(self):
        self.assertEqual(self.run_check(sample(8, 7)), [])
        self.assertEqual(self.run_check(sample(8))[-1], call("pulls/12", "-X", "PATCH", "-f", "state=closed"))
        self.assertEqual(self.run_check(sample(8, labels=[policy.OVERRIDE])), [])
        pr = sample()
        pr["closingIssuesReferences"] = connection()
        self.assertEqual(self.run_check(pr), [
            call("issues/12/labels", "-f", "labels[]=" + policy.WAIT),
            call("issues/12/comments", "-f", "body=" + policy.NOTICE)])

    def test_identities(self):
        pr = sample(8)
        pr["author"]["login"] = "Maintainer"
        self.assertEqual(self.run_check(pr, bursts={7}), [])
        pr["author"] = {"__typename": "Bot", "databaseId": 49699333}
        self.assertEqual(self.run_check(pr), [])
        pr["author"]["databaseId"] = 123
        self.assertEqual(self.run_check(pr)[-1].args[-1], "state=closed")
        pr["author"] = None
        self.assertEqual(self.run_check(pr)[0].args[-1], "labels[]=needs-triage")

    def test_ambiguity(self):
        pr = sample(8)
        issue = pr["closingIssuesReferences"]["nodes"][0]
        for refs in ([issue, issue], [None], [dict(issue, state="CLOSED")],
                     [dict(issue, repository={"nameWithOwner": "other/project"})],
                     [dict(issue, assignees=connection(None))],
                     [dict(issue, assignees={"pageInfo": {"hasNextPage": True}})]):
            pr["closingIssuesReferences"] = connection(*refs)
            self.assertEqual(self.run_check(pr), [call("issues/12/labels", "-f", "labels[]=needs-triage")])

    def test_timer(self):
        pr = sample(labels=[policy.WAIT])
        self.assertEqual(self.run_check(pr, [warning(48 - 1 / 3600)]), [])
        self.assertEqual(self.run_check(pr, [warning()])[-1].args[-1], "state=closed")
        reminder = [call("issues/12/comments", "-f", "body=" + policy.NOTICE)]
        self.assertEqual(self.run_check(pr, [warning(user=7)]), reminder)
        # Reopening a still-unassigned PR keeps the original reminder.
        self.assertEqual(self.run_check(sample(), [warning()])[-1].args[-1], "state=closed")

    def test_duplicate_warnings(self):
        comments = [warning(), dict(warning(2), id=56)]
        self.assertEqual(self.run_check(sample(), comments)[-1].args[-1], "state=closed")
        self.assertEqual([c.args[0] for c in self.run_check(sample(7), comments)],
                         ["issues/comments/55", "issues/comments/56"])

    def test_removed_label_keeps_original_deadline(self):
        self.assertEqual(self.run_check(sample(), [warning(12)]),
                         [call("issues/12/labels", "-f", "labels[]=needs-assignment")])
        self.assertEqual(self.run_check(sample(), [warning(49)])[-1].args[-1], "state=closed")
        self.assertEqual(self.run_check(sample(7), [warning()])[0].args[0], "issues/comments/55")

    def test_api_failure_does_not_skip_remaining_prs(self):
        rows = [{"number": n, "created_at": NOW.isoformat(), "user": None} for n in (1, 2)]
        with patch.object(policy, "pages", side_effect=[rows, []]), \
                patch.object(policy, "reconcile", side_effect=[subprocess.CalledProcessError(1, "gh"), None]) as check:
            with self.assertRaisesRegex(RuntimeError, r"PRs \[1\]"):
                policy.main(True, NOW)
            self.assertEqual([c.args[0] for c in check.call_args_list], [1, 2])

    def test_triage_preserves_deadline(self):
        pr = sample(labels=[policy.WAIT])
        refs = pr["closingIssuesReferences"]["nodes"]
        refs.append(dict(refs[0], number=43))
        self.assertEqual(self.run_check(pr, [warning(49)]),
                         [call("issues/12/labels", "-f", "labels[]=needs-triage")])
        refs.pop()
        self.assertEqual(self.run_check(pr, [warning(49)])[-1].args[-1], "state=closed")

    def test_resolution(self):
        for pr in (sample(7, labels=[policy.WAIT]), sample(labels=[policy.WAIT, policy.OVERRIDE])):
            writes = self.run_check(pr, [warning()])
            self.assertEqual(writes[0].args[:3], ("issues/comments/55", "-X", "PATCH"))
            self.assertEqual(writes[1], call("issues/12/labels/needs-assignment", "-X", "DELETE"))

    def test_stale_and_ineligible(self):
        pr = sample(8)
        for changed in (sample(7), sample(8, labels=[policy.OVERRIDE]), dict(pr, headRefOid="def")):
            self.assertEqual(self.run_check(pr, refresh=[pr, changed]), [])
            self.assertEqual(len(self.run_check(pr, refresh=[pr, pr, changed])), 1)
        self.assertEqual(self.run_check(dict(pr, state="CLOSED")), [])
        self.assertEqual(self.run_check(dict(pr, baseRefName="next")), [])
        self.assertEqual(self.run_check(pr, apply=False), [])
        pr["labels"]["pageInfo"]["hasNextPage"] = True
        self.assertEqual(self.run_check(pr), [])

    def test_burst_and_cutoff(self):
        self.assertEqual(self.run_check(sample(7), bursts={7}),
                         [call("issues/12/labels", "-f", "labels[]=needs-triage")])
        recent = datetime.now(timezone.utc).isoformat()
        rows = [{"number": n, "created_at": recent if n else START, "user": {"id": 7}} for n in range(4)]
        with patch.object(policy, "api", side_effect=[[rows[:2], rows[2:]], [[]]]), \
                patch.object(policy, "reconcile") as check:
            policy.main(False, NOW)
            self.assertEqual([(c.args[0], c.args[2]) for c in check.call_args_list],
                             [(1, {7}), (2, {7}), (3, {7})])
