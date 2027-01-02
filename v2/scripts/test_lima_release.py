"""Exercise the exact hosted check selector with offline check-suite fixtures."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class LimaRelease(unittest.TestCase):
    def test_check_suite(self):
        workflow = Path(__file__).resolve().parents[2] / ".github/workflows/lima-provenance.yml"
        gate = workflow.read_text().split("        run: |\n", 1)[1].split("\n  build:", 1)[0]
        sha = "3" * 40
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out = root / "output"
            for case in ("pass", "failure", "wrong-branch", "wrong-source", "wrong-app", "duplicate"):
                with self.subTest(case=case):
                    out.write_text("")
                    check = dict(id=123, name="Fleet canary", app=dict(id=15368), status="completed",
                                 conclusion="failure" if case == "failure" else "success", check_suite=dict(id=456))
                    suite = dict(id=456, head_branch="other" if case == "wrong-branch" else "master",
                                 head_sha="4"*40 if case == "wrong-source" else sha,
                                 app=dict(id=123 if case == "wrong-app" else 15368))
                    checks = [check, dict(check, id=124)] if case == "duplicate" else [check]
                    env = dict(PATH=os.environ["PATH"], REQUIRED_CHECKS="Fleet canary\t15368", DEFAULT_BRANCH="master",
                               GITHUB_SHA=sha, GITHUB_REPOSITORY="antiartificial/norn", GITHUB_OUTPUT=str(out),
                               SUITE=json.dumps(suite), CHECKS=json.dumps([dict(check_runs=checks)]))
                    fixture = """
gh() { case "$*" in
  *check-suites/*) echo "$SUITE";;
  *check-runs*) echo "$CHECKS";;
  *) return 2;;
esac; }
sleep() { exit 9; }
"""
                    result = subprocess.run(["bash", "-c", fixture + gate], env=env,
                                            capture_output=True, text=True, timeout=30)
                    self.assertEqual(result.returncode == 0, case == "pass", result.stderr)
                    self.assertEqual(out.read_text(), f"source_sha={sha}\n" if case == "pass" else "")


if __name__ == "__main__":
    unittest.main()
