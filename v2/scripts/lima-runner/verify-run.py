"""Read-only admission checks. Never mint JIT credentials on a PR or without review."""
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys

REPO = "antiartificial/norn"
CALLER = ".github/workflows/lima-canary.yml"
SIGNER = REPO + "/.github/workflows/lima-provenance.yml"
PIN = "f049649f45bc94ba20a71a1f7f1c76320981869c"


def get(path):
    return json.loads(subprocess.check_output(["gh", "api", "--hostname", "github.com",
                                               "repos/" + REPO + "/" + path]))


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def check(intent, lookup=get):
    require(len(intent) == 10, "invalid owner intent")
    version, repo, workflow, sha, run, attempt, name, audience, ca, artifact = intent
    require((version, repo, workflow) == ("norn-lima-v1", REPO, REPO + "/" + CALLER + "@refs/heads/master"),
            "wrong caller")
    require(re.fullmatch("[1-9][0-9]*", run) and attempt == "1" and name == "norn-lima-" + run,
            "unexpected runner identity")
    require(re.fullmatch("lima-[0-9a-f]{12}", audience) and re.fullmatch("[0-9a-f]{64}", ca)
            and re.fullmatch("ghcr.io/antiartificial/norn-lima-canary@sha256:[0-9a-f]{64}", artifact),
            "invalid release binding")
    branch = lookup("branches/master")
    require(branch["protected"] is True and branch["commit"]["sha"] == sha, "stale or unprotected source")
    env = lookup("environments/lima-release")
    rules = env["protection_rules"]
    require(env["can_admins_bypass"] is False and env["deployment_branch_policy"]["custom_branch_policies"]
            and any(r["type"] == "required_reviewers" and r["prevent_self_review"] is True
                    and r["reviewers"] for r in rules), "missing independent environment review")
    reviewers = {entry["reviewer"]["id"] for rule in rules if rule["type"] == "required_reviewers"
                 and rule["prevent_self_review"] is True for entry in rule["reviewers"] if entry["type"] == "User"}
    branches = lookup("environments/lima-release/deployment-branch-policies")
    require(branches["total_count"] == 1 and [(b["name"], b["type"]) for b in branches["branch_policies"]]
            == [("master", "branch")], "unsafe environment branches")
    path = "actions/runs/" + run
    info = lookup(path)
    require(info["event"] == "push" and info["head_branch"] == "master" and info["head_sha"] == sha
            and info["head_repository"]["id"] == 1154193898 and info["run_attempt"] == 1
            and info["path"] == CALLER and info["id"] == int(run) and info["status"] == "in_progress",
            "not an active protected Lima push")
    require(any(w["path"] == SIGNER + "@" + PIN and w["sha"] == PIN for w in info["referenced_workflows"]),
            "unreviewed reusable workflow")
    reviews = [r for r in lookup(path + "/approvals")
               if any(e["name"] == "lima-release" for e in r["environments"])]
    require(len(reviews) == 1 and reviews[0]["state"] == "approved"
            and reviews[0]["user"]["id"] in reviewers
            and reviews[0]["user"]["id"] != info["actor"]["id"], "missing independent approval")
    jobs = lookup(path + "/jobs?filter=latest&per_page=100")
    require(jobs["total_count"] == len(jobs["jobs"]), "incomplete job list")
    by_name = {j["name"]: j for j in jobs["jobs"]}
    require(len(by_name) == len(jobs["jobs"]) and set(by_name) ==
            {"rehearsal / required-checks", "rehearsal / build", "rehearsal / deploy"}, "unexpected jobs")
    require(all(by_name["rehearsal / " + job]["conclusion"] == "success"
                for job in ("required-checks", "build")), "release evidence incomplete")
    deploy = by_name["rehearsal / deploy"]
    require(deploy["status"] == "queued" and deploy["head_sha"] == sha and set(deploy["labels"]) ==
            {"self-hosted", "Linux", "X64", "norn-lima-ephemeral", "norn-lima-run-" + run},
            "expected deployment job is not queued")


def main(root):
    require(root.is_dir() and not root.is_symlink() and root.stat().st_mode & 0o022 == 0,
            "unsafe authorization directory")
    for name in ("intent", "intent.sig", "allowed_signers", "ca.pem"):
        path = root / name
        require(path.is_file() and not path.is_symlink() and path.stat().st_mode & 0o022 == 0,
                "unsafe authorization material")
    raw = (root / "intent").read_bytes()
    subprocess.run(["ssh-keygen", "-Y", "verify", "-f", str(root / "allowed_signers"),
                    "-I", "lima-owner", "-n", "norn-lima-release", "-s", str(root / "intent.sig")],
                   input=raw, check=True)
    intent = raw.decode("ascii").splitlines()
    require(len(intent) == 10 and hashlib.sha256((root / "ca.pem").read_bytes()).hexdigest() == intent[8],
            "route CA differs from signed intent")
    check(intent)
    print("Verified queued deployment and owner intent. No runner registered.")


if __name__ == "__main__":
    main(Path(sys.argv[1]))
