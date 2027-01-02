import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("verify", Path(__file__).with_name("verify-run.py"))
verify = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify)


class TestRunner(unittest.TestCase):
    def setUp(self):
        sha = "1" * 40
        self.intent = ["norn-lima-v1", verify.REPO, verify.REPO + "/" + verify.CALLER + "@refs/heads/master",
                       sha, "123", "1", "norn-lima-123", "lima-123456789abc", "a"*64,
                       "ghcr.io/antiartificial/norn-lima-canary@sha256:" + "b"*64]
        self.run = dict(event="push", head_branch="master", head_sha=sha, head_repository=dict(id=1154193898),
                        run_attempt=1, path=verify.CALLER, id=123, status="in_progress", actor=dict(id=22),
                        referenced_workflows=[dict(path=verify.SIGNER+"@"+verify.PIN, sha=verify.PIN)])
        self.env = dict(can_admins_bypass=False, deployment_branch_policy=dict(custom_branch_policies=True),
                        protection_rules=[dict(type="required_reviewers", prevent_self_review=True, reviewers=[1])])
        self.review = dict(user=dict(id=1), state="approved", environments=[dict(name="lima-release")])
        self.jobs = [dict(name="rehearsal / "+job, conclusion="success") for job in ("required-checks", "build")]
        self.jobs.append(dict(name="rehearsal / deploy", status="queued", head_sha=sha,
                              labels=["self-hosted", "Linux", "X64", "norn-lima-ephemeral", "norn-lima-run-123"]))
        self.answers = {
            "branches/master": dict(protected=True, commit=dict(sha=sha)),
            "environments/lima-release": self.env,
            "environments/lima-release/deployment-branch-policies":
                dict(total_count=1, branch_policies=[dict(name="master", type="branch")]),
            "actions/runs/123": self.run, "actions/runs/123/approvals": [self.review],
            "actions/runs/123/jobs?filter=latest&per_page=100": dict(total_count=3, jobs=self.jobs),
        }

    def test_exact_job(self):
        verify.check(self.intent, self.answers.__getitem__)

    def test_rejections(self):
        for obj, key, value in [(self.run, "event", "pull_request"), (self.run, "run_attempt", 2),
                                (self.run, "referenced_workflows", []), (self.env, "can_admins_bypass", True),
                                (self.review, "user", dict(id=22)), (self.review, "state", "rejected"),
                                (self.jobs[0], "conclusion", "skipped"), (self.jobs[2], "labels", ["self-hosted"]),
                                (self.jobs[2], "status", "completed"), (self.jobs[2], "head_sha", "0"*40)]:
            with self.subTest(key=key):
                old, obj[key] = obj[key], value
                with self.assertRaises(ValueError):
                    verify.check(self.intent, self.answers.__getitem__)
                obj[key] = old


if __name__ == "__main__":
    unittest.main()
