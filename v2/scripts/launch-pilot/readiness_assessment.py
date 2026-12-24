#!/usr/bin/env python3
"""Offline readiness assessment for guided-launch rehearsal evidence."""

from __future__ import annotations

import argparse
import json
import sys
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Mapping, Sequence


AUTHORIZATION_NOTICE = (
    "This is a local simulation and planning aid only; separate authorization "
    "is required before any staging or deployment action."
)
VALID_MODES = {"healthy", "failed-canary", "failed-route", "stale", "interrupted"}
VALID_STATUSES = {"verified", "rolled-back", "blocked", "interrupted"}


@dataclass(frozen=True)
class Blocker:
    code: str
    message: str
    action: str

    def as_dict(self) -> dict[str, str]:
        return {"code": self.code, "message": self.message, "action": self.action}


@dataclass(frozen=True)
class Assessment:
    ready: bool
    blockers: tuple[Blocker, ...]

    def as_dict(self) -> dict[str, Any]:
        return {
            "assessment": "ready" if self.ready else "blocked",
            "localSimulation": True,
            "authorization": AUTHORIZATION_NOTICE,
            "blockers": [blocker.as_dict() for blocker in self.blockers],
        }


def _block(blockers: list[Blocker], code: str, message: str, action: str) -> None:
    blockers.append(Blocker(code, message, action))


def _nonempty_string(value: Any) -> bool:
    return isinstance(value, str) and bool(value.strip())


def _parse_time(value: Any) -> datetime | None:
    if not _nonempty_string(value):
        return None
    candidate = value.strip()
    if candidate.endswith("Z"):
        candidate = candidate[:-1] + "+00:00"
    try:
        parsed = datetime.fromisoformat(candidate)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return None
    return parsed.astimezone(timezone.utc)


def _has_observation(
    rehearsal: Mapping[str, Any], *, signal: str, result: str, revision: str
) -> bool:
    observations = rehearsal.get("observations")
    return isinstance(observations, list) and any(
        isinstance(item, Mapping)
        and item.get("signal") == signal
        and item.get("result") == result
        and item.get("revision") == revision
        for item in observations
    )


def _verification_status(rehearsal: Mapping[str, Any]) -> Any:
    verification = rehearsal.get("verification")
    return verification.get("status") if isinstance(verification, Mapping) else None


def _validate_rehearsal_shape(
    name: str,
    value: Any,
    blockers: list[Blocker],
) -> Mapping[str, Any] | None:
    if not isinstance(value, Mapping):
        _block(
            blockers,
            f"{name}.invalid",
            f"{name} must be a single rehearsal JSON object.",
            f"Provide the M3 {name} response object.",
        )
        return None

    string_fields = (
        "reviewId",
        "operationId",
        "revision",
        "mode",
        "status",
        "activeRevision",
        "updatedAt",
    )
    for field in string_fields:
        if not _nonempty_string(value.get(field)):
            _block(
                blockers,
                f"{name}.{field}.missing",
                f"{name}.{field} must be a non-empty string.",
                f"Record {field} in the local M3 rehearsal evidence.",
            )

    if value.get("mode") not in VALID_MODES:
        _block(
            blockers,
            f"{name}.mode.invalid",
            f"{name}.mode is not an M3 rehearsal mode.",
            "Use an M3 rehearsal response without rewriting its mode.",
        )
    if value.get("status") not in VALID_STATUSES:
        _block(
            blockers,
            f"{name}.status.invalid",
            f"{name}.status is not an M3 rehearsal status.",
            "Use an M3 rehearsal response without rewriting its status.",
        )

    observations = value.get("observations")
    if not isinstance(observations, list):
        _block(
            blockers,
            f"{name}.observations.invalid",
            f"{name}.observations must be an array.",
            "Include the route and canary observations from M3.",
        )
    else:
        for index, observation in enumerate(observations):
            if not isinstance(observation, Mapping):
                _block(
                    blockers,
                    f"{name}.observations.invalid",
                    f"{name}.observations[{index}] must be an object.",
                    "Replace the malformed observation with M3 output.",
                )
                continue
            if observation.get("signal") not in {"route", "canary"}:
                _block(
                    blockers,
                    f"{name}.observations.signal.invalid",
                    f"{name}.observations[{index}].signal is invalid.",
                    "Use route or canary evidence from M3.",
                )
            if observation.get("result") not in {"pass", "fail"}:
                _block(
                    blockers,
                    f"{name}.observations.result.invalid",
                    f"{name}.observations[{index}].result is invalid.",
                    "Use pass or fail evidence from M3.",
                )
            for field in ("name", "revision", "observedAt"):
                if not _nonempty_string(observation.get(field)):
                    _block(
                        blockers,
                        f"{name}.observations.{field}.missing",
                        f"{name}.observations[{index}].{field} is missing.",
                        "Use complete observation evidence from M3.",
                    )

    verification = value.get("verification")
    if not isinstance(verification, Mapping):
        _block(
            blockers,
            f"{name}.verification.invalid",
            f"{name}.verification must be an object.",
            "Include verification status and findings from M3.",
        )
    else:
        if verification.get("status") not in {"verified", "failed", "unknown"}:
            _block(
                blockers,
                f"{name}.verification.status.invalid",
                f"{name}.verification.status is invalid.",
                "Use an M3 verification status without rewriting it.",
            )
        if not isinstance(verification.get("findings"), list):
            _block(
                blockers,
                f"{name}.verification.findings.invalid",
                f"{name}.verification.findings must be an array.",
                "Include the M3 verification findings array.",
            )

    events = value.get("events")
    if not isinstance(events, list) or not all(isinstance(item, str) for item in events):
        _block(
            blockers,
            f"{name}.events.invalid",
            f"{name}.events must be an array of strings.",
            "Include the M3 event descriptions.",
        )
    elif not any("local simulation" in item.lower() for item in events):
        _block(
            blockers,
            f"{name}.local-simulation.missing",
            f"{name} does not identify itself as a local simulation.",
            "Regenerate the evidence with the required local-simulation boundary.",
        )
    return value


def _check_freshness(
    name: str,
    rehearsal: Mapping[str, Any],
    blockers: list[Blocker],
    *,
    now: datetime,
    max_age: timedelta,
) -> None:
    timestamps: list[tuple[str, Any]] = [("updatedAt", rehearsal.get("updatedAt"))]
    observations = rehearsal.get("observations")
    if isinstance(observations, list):
        timestamps.extend(
            (f"observations[{index}].observedAt", item.get("observedAt"))
            for index, item in enumerate(observations)
            if isinstance(item, Mapping)
        )

    for field, value in timestamps:
        parsed = _parse_time(value)
        if parsed is None:
            _block(
                blockers,
                f"{name}.timestamp.invalid",
                f"{name}.{field} must be an ISO-8601 timestamp with a timezone.",
                "Record fresh, timezone-qualified local rehearsal evidence.",
            )
        elif parsed > now + timedelta(seconds=60):
            _block(
                blockers,
                f"{name}.timestamp.future",
                f"{name}.{field} is more than 60 seconds in the future.",
                "Correct the evidence clock and rerun the local rehearsal.",
            )
        elif now - parsed > max_age:
            _block(
                blockers,
                f"{name}.timestamp.stale",
                f"{name}.{field} is older than {int(max_age.total_seconds())} seconds.",
                "Rerun the local rehearsal and assess its fresh output.",
            )


def assess(
    evidence: Any,
    *,
    now: datetime | None = None,
    max_age_seconds: int = 900,
) -> Assessment:
    """Assess synthetic M3 evidence without performing any external action."""
    blockers: list[Blocker] = []
    if not isinstance(evidence, Mapping):
        return Assessment(
            False,
            (
                Blocker(
                    "input.invalid",
                    "Input must be one local JSON object.",
                    "Provide a single M4 evidence object.",
                ),
            ),
        )
    if max_age_seconds <= 0:
        return Assessment(
            False,
            (
                Blocker(
                    "freshness.invalid",
                    "max_age_seconds must be positive.",
                    "Choose a positive freshness window.",
                ),
            ),
        )

    supplied_time = now or datetime.now(timezone.utc)
    if supplied_time.tzinfo is None:
        raise ValueError("now must include a timezone")
    current_time = supplied_time.astimezone(timezone.utc)

    for field in ("owner", "rollbackRevision", "target", "healthRoute", "workerCanary"):
        if not _nonempty_string(evidence.get(field)):
            _block(
                blockers,
                f"{field}.missing",
                f"{field} must be a non-empty string.",
                f"Name the {field} in the offline readiness evidence.",
            )

    if evidence.get("target") != "staging":
        _block(
            blockers,
            "target.not-staging",
            "target must be exactly staging.",
            "Prepare a staging-only plan; this assessment does not authorize it.",
        )

    rehearsal = _validate_rehearsal_shape("rehearsal", evidence.get("rehearsal"), blockers)
    rollback = _validate_rehearsal_shape(
        "rollbackRehearsal", evidence.get("rollbackRehearsal"), blockers
    )

    max_age = timedelta(seconds=max_age_seconds)
    if rehearsal is not None:
        _check_freshness("rehearsal", rehearsal, blockers, now=current_time, max_age=max_age)
        revision = rehearsal.get("revision")
        if rehearsal.get("mode") != "healthy" or rehearsal.get("status") != "verified":
            _block(
                blockers,
                "healthy-rehearsal.unverified",
                "The primary rehearsal must be healthy with verified status.",
                "Run the local healthy rehearsal and retain its verified result.",
            )
        if _verification_status(rehearsal) != "verified":
            _block(
                blockers,
                "healthy-verification.failed",
                "The primary rehearsal verification is not verified.",
                "Resolve its findings before reassessing.",
            )
        if rehearsal.get("activeRevision") != revision:
            _block(
                blockers,
                "healthy-revision.mismatch",
                "The healthy rehearsal activeRevision does not match revision.",
                "Provide evidence that the rehearsed revision became healthy locally.",
            )
        for signal, label in (("route", "service route"), ("canary", "worker canary")):
            if not _has_observation(rehearsal, signal=signal, result="pass", revision=revision):
                _block(
                    blockers,
                    f"healthy-{signal}.missing",
                    f"The healthy rehearsal lacks a passing {label} observation for its revision.",
                    f"Capture a passing local {label} observation.",
                )

    if rollback is not None:
        _check_freshness(
            "rollbackRehearsal", rollback, blockers, now=current_time, max_age=max_age
        )
        failed_revision = rollback.get("revision")
        rollback_revision = evidence.get("rollbackRevision")
        if rollback.get("mode") != "failed-canary" or rollback.get("status") != "rolled-back":
            _block(
                blockers,
                "rollback-rehearsal.unverified",
                "The rollback rehearsal must be failed-canary with rolled-back status.",
                "Run the local failed-canary rehearsal through verified rollback.",
            )
        if _verification_status(rollback) != "failed":
            _block(
                blockers,
                "rollback-verification.failed",
                "The candidate must fail verification in the canary failure scenario.",
                "Resolve its findings before reassessing.",
            )
        if rollback_revision == failed_revision:
            _block(blockers, "rollback.same-revision", "The fallback is the candidate itself.", "Use a different previously verified revision.")
        if rollback.get("activeRevision") != rollback_revision:
            _block(
                blockers,
                "rollback-revision.mismatch",
                "rollbackRehearsal.activeRevision does not match rollbackRevision.",
                "Bind the rollback plan to the revision restored by the local rehearsal.",
            )
        if not _has_observation(
            rollback, signal="canary", result="fail", revision=failed_revision
        ):
            _block(
                blockers,
                "failed-canary.missing",
                "The rollback rehearsal lacks the expected failed canary observation.",
                "Capture the local canary failure that triggered rollback.",
            )
        for signal, label in (("route", "service route"), ("canary", "worker canary")):
            if not _has_observation(
                rollback, signal=signal, result="pass", revision=rollback_revision
            ):
                _block(
                    blockers,
                    f"recovered-{signal}.missing",
                    f"The rollback rehearsal lacks a passing recovered {label} observation.",
                    f"Capture a passing local {label} observation after rollback.",
                )

    if rehearsal is not None and rollback is not None:
        if rehearsal.get("operationId") != rollback.get("operationId"):
            _block(blockers, "operation.mismatch", "The operation IDs differ.", "Use the same approved rehearsal operation.")
        if rehearsal.get("reviewId") != rollback.get("reviewId"):
            _block(
                blockers,
                "review.mismatch",
                "The rehearsal review IDs do not match.",
                "Use evidence from the same M2-rehearsed launch review.",
            )
        if rehearsal.get("revision") != rollback.get("revision"):
            _block(
                blockers,
                "candidate-revision.mismatch",
                "The healthy and failed-canary rehearsals do not test the same revision.",
                "Rehearse the same candidate revision in both modes.",
            )

    return Assessment(not blockers, tuple(blockers))


def _render_text(assessment: Assessment) -> str:
    lines = [
        f"M4 offline readiness: {'READY' if assessment.ready else 'BLOCKED'}",
        AUTHORIZATION_NOTICE,
    ]
    if assessment.blockers:
        lines.append("Blockers:")
        lines.extend(
            f"- [{item.code}] {item.message} Action: {item.action}"
            for item in assessment.blockers
        )
    else:
        lines.append("No evidence blockers found. This does not approve or apply a rollout.")
    return "\n".join(lines)


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Assess local synthetic launch-rehearsal evidence; never applies changes."
    )
    parser.add_argument("evidence", type=Path, help="path to one local JSON evidence object")
    parser.add_argument(
        "--max-age-seconds",
        type=int,
        default=900,
        help="maximum evidence age (default: 900)",
    )
    parser.add_argument("--json", action="store_true", help="emit machine-readable JSON")
    return parser


def main(argv: Sequence[str] | None = None, *, now: datetime | None = None) -> int:
    args = _parser().parse_args(argv)
    try:
        with args.evidence.open("r", encoding="utf-8") as handle:
            evidence = json.load(handle)
    except (OSError, json.JSONDecodeError) as error:
        assessment = Assessment(
            False,
            (
                Blocker(
                    "input.unreadable",
                    f"Could not read one local JSON object: {error}",
                    "Fix the local evidence file and retry.",
                ),
            ),
        )
    else:
        assessment = assess(
            evidence,
            now=now,
            max_age_seconds=args.max_age_seconds,
        )

    if args.json:
        print(json.dumps(assessment.as_dict(), indent=2, sort_keys=True))
    else:
        print(_render_text(assessment))
    return 0 if assessment.ready else 1


if __name__ == "__main__":
    sys.exit(main())
