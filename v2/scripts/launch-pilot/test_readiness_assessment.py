#!/usr/bin/env python3

from __future__ import annotations

import contextlib
import io
import json
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path

import readiness_assessment as readiness


NOW = datetime(2026, 12, 24, 18, 0, tzinfo=timezone.utc)
FRESH = "2026-12-24T17:58:00Z"


def rehearsal(*, mode: str, status: str, active_revision: str) -> dict:
    observations = [
        {
            "name": "service health route",
            "revision": active_revision,
            "signal": "route",
            "result": "pass",
            "observedAt": FRESH,
        },
        {
            "name": "worker canary",
            "revision": active_revision,
            "signal": "canary",
            "result": "pass",
            "observedAt": FRESH,
        },
    ]
    if mode == "failed-canary":
        observations.insert(
            0,
            {
                "name": "candidate worker canary",
                "revision": "candidate-r7",
                "signal": "canary",
                "result": "fail",
                "observedAt": FRESH,
            },
        )
    return {
        "reviewId": "review-17",
        "operationId": "operation-17",
        "revision": "candidate-r7",
        "mode": mode,
        "status": status,
        "activeRevision": active_revision,
        "observations": observations,
        "verification": {"status": "failed" if mode == "failed-canary" else "verified", "findings": []},
        "events": ["local simulation only", f"completed {mode} rehearsal"],
        "updatedAt": FRESH,
    }


def valid_evidence() -> dict:
    return {
        "rehearsal": rehearsal(
            mode="healthy", status="verified", active_revision="candidate-r7"
        ),
        "rollbackRehearsal": rehearsal(
            mode="failed-canary", status="rolled-back", active_revision="stable-r6"
        ),
        "owner": "release-owner",
        "rollbackRevision": "stable-r6",
        "target": "staging",
        "healthRoute": "/healthz",
        "workerCanary": "synthetic-worker-canary",
    }


class AssessmentTests(unittest.TestCase):
    def test_accepts_complete_fresh_local_evidence(self) -> None:
        result = readiness.assess(valid_evidence(), now=NOW)

        self.assertTrue(result.ready)
        self.assertEqual(result.blockers, ())
        self.assertTrue(result.as_dict()["localSimulation"])
        self.assertIn("separate authorization", result.as_dict()["authorization"])

    def test_reports_specific_recovery_and_revision_blockers(self) -> None:
        evidence = valid_evidence()
        rollback = evidence["rollbackRehearsal"]
        rollback["activeRevision"] = "unexpected-r5"
        rollback["observations"] = rollback["observations"][:1]

        result = readiness.assess(evidence, now=NOW)
        codes = {blocker.code for blocker in result.blockers}

        self.assertFalse(result.ready)
        self.assertIn("rollback-revision.mismatch", codes)
        self.assertIn("recovered-route.missing", codes)
        self.assertIn("recovered-canary.missing", codes)

    def test_rejects_stale_or_non_local_evidence(self) -> None:
        evidence = valid_evidence()
        evidence["rehearsal"]["updatedAt"] = "2026-12-24T16:00:00Z"
        evidence["rehearsal"]["events"] = ["completed rehearsal"]

        result = readiness.assess(evidence, now=NOW)
        codes = {blocker.code for blocker in result.blockers}

        self.assertIn("rehearsal.timestamp.stale", codes)
        self.assertIn("rehearsal.local-simulation.missing", codes)

    def test_rejects_non_staging_and_incomplete_plan(self) -> None:
        evidence = valid_evidence()
        evidence["target"] = "production"
        evidence["owner"] = " "
        evidence["rollbackRevision"] = ""

        result = readiness.assess(evidence, now=NOW)
        codes = {blocker.code for blocker in result.blockers}

        self.assertIn("target.not-staging", codes)
        self.assertIn("owner.missing", codes)
        self.assertIn("rollbackRevision.missing", codes)

    def test_rejects_malformed_contract_shape(self) -> None:
        evidence = valid_evidence()
        evidence["rehearsal"]["verification"] = []
        evidence["rehearsal"]["observations"] = "not-an-array"

        result = readiness.assess(evidence, now=NOW)
        codes = {blocker.code for blocker in result.blockers}

        self.assertIn("rehearsal.verification.invalid", codes)
        self.assertIn("rehearsal.observations.invalid", codes)

    def test_cli_json_output_is_blocked_and_repeats_authorization_boundary(self) -> None:
        evidence = valid_evidence()
        evidence["workerCanary"] = ""
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "evidence.json"
            path.write_text(json.dumps(evidence), encoding="utf-8")
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                exit_code = readiness.main([str(path), "--json"], now=NOW)

        payload = json.loads(output.getvalue())
        self.assertEqual(exit_code, 1)
        self.assertEqual(payload["assessment"], "blocked")
        self.assertIn("separate authorization", payload["authorization"])
        self.assertEqual(payload["blockers"][0]["code"], "workerCanary.missing")

    def test_cli_rejects_non_object_json(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "evidence.json"
            path.write_text("[]", encoding="utf-8")
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                exit_code = readiness.main([str(path), "--json"], now=NOW)

        payload = json.loads(output.getvalue())
        self.assertEqual(exit_code, 1)
        self.assertEqual(payload["blockers"][0]["code"], "input.invalid")


if __name__ == "__main__":
    unittest.main()
