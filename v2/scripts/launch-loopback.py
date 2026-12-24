"""Exercise only the two checked-in lab programs. Run via test-offline-launch."""
import datetime
import http.client
import json
from pathlib import Path
import secrets
import selectors
import subprocess
import sys

binary, endpoint = sys.argv[1:]
fixtures = Path("internal/launchlab/testdata")


def verify(name, signal):
    root = fixtures / name
    sample = json.loads((root / "expected.json").read_text())
    intent = dict(sample["plan"]["intent"], workloads=[])
    request = dict(intent=intent, checks=sample["checks"])

    def run():
        return json.loads(subprocess.check_output(
            [binary, root / "repo"], input=json.dumps(request), text=True, timeout=10))

    plan = run()
    if plan["readiness"]["status"] != "ready" or plan["verification"]["status"] != "unknown":
        raise RuntimeError(plan)
    workload, = plan["plan"]["intent"]["workloads"]
    request["observations"] = [dict(
        name=workload["name"], revision=intent["revision"], signal=signal,
        result="pass", observedAt=datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))]
    result = run()
    if result["verification"]["status"] != "verified":
        raise RuntimeError(result)
    print(f"{name}: observed {signal}, verified with synthetic checks and revision")


with subprocess.Popen([endpoint, "--loopback-test"], stdout=subprocess.PIPE, text=True) as app:
    try:
        with selectors.DefaultSelector() as selector:
            selector.register(app.stdout, selectors.EVENT_READ)
            if not selector.select(10):
                raise TimeoutError("fixture listener")
        conn = http.client.HTTPConnection("127.0.0.1", int(app.stdout.readline()), timeout=5)
        try:
            conn.request("GET", "/readyz")
            response = conn.getresponse()
            if response.status != 200 or response.read() != b"ready":
                raise RuntimeError("unexpected /readyz response")
        finally:
            conn.close()
        verify("go-http", "route")
    finally:
        app.kill()

job = "canary-" + secrets.token_hex(12)
answer = subprocess.check_output(
    [sys.executable, "-I", fixtures / "python-worker/repo/worker.py", "--canary"],
    input=job + "\n", text=True, timeout=5)
if answer.strip() != job.upper():
    raise RuntimeError("worker canary mismatch")
verify("python-worker", "canary")
