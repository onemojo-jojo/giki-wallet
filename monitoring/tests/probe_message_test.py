"""When the outside check posts to Discord, over several workflow runs."""
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = pathlib.Path(__file__).resolve().parents[2]
PROBE = ROOT / "monitoring" / "probe" / "probe.py"
OUTAGE = {"readiness": "HTTP 503"}


class FakeServices(BaseHTTPRequestHandler):
    """Discord, and the two GitHub API calls that return the previous run's steps."""

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.posts.append((self.server.discord_status, self.headers["User-Agent"], body))
        self.reply(self.server.discord_status, {})

    def do_GET(self):
        runs = self.server.runs
        if self.server.api_down:
            self.reply(500, {})
        elif "/workflows/site-probe.yml/runs?status=completed" in self.path:
            self.reply(200, {"workflow_runs": [{"id": len(runs)}] if runs else []})
        else:
            self.reply(200, {"jobs": [{"steps": runs[int(self.path.split("/")[-2]) - 1]}]})

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Length", str(0 if status == 204 else len(data)))
        self.end_headers()
        if status != 204:
            self.wfile.write(data)

    def log_message(self, *args):
        pass


class OutsideCheckTest(unittest.TestCase):
    def setUp(self):
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), FakeServices)
        self.server.posts, self.server.runs, self.server.api_down = [], [], False
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    def run_workflow(self, failures, discord=204):
        """One run: the check's result, then the real notify step. Returns what was delivered."""
        self.server.discord_status, self.server.posts = discord, []
        url = f"http://127.0.0.1:{self.server.server_port}"
        with tempfile.TemporaryDirectory() as folder:
            result = pathlib.Path(folder, "probe.json")
            result.write_text(json.dumps(failures))
            env = {**os.environ, "RESULT_FILE": str(result), "DISCORD_WEBHOOK_URL": url + "/secret-token", "GH_TOKEN": "t",
                   "GITHUB_API_URL": url, "GITHUB_REPOSITORY": "o/r", "PROBE_POST_RETRY_DELAY": "0"}
            step = subprocess.run([sys.executable, str(PROBE), "notify"], env=env, capture_output=True, text=True, timeout=30)
        self.assertNotIn("secret-token", step.stdout + step.stderr)
        self.server.runs.append([
            {"name": "Check the site", "conclusion": "failure" if failures else "success"},
            {"name": "Tell Discord", "conclusion": "failure" if step.returncode else "success"},
        ])
        return [body["content"] for status, _, body in self.server.posts if status == 204]

    def assert_sent(self, delivered, text):
        self.assertEqual(len(delivered), 1)
        self.assertIn(text, delivered[0])

    def test_outage_is_reported_once_discord_recovers(self):
        self.assertEqual(self.run_workflow(OUTAGE, discord=500), [])
        self.assertEqual(len(self.server.posts), 3)  # it retried within the run
        self.assert_sent(self.run_workflow(OUTAGE), "readiness: HTTP 503")
        self.assertEqual(self.run_workflow(OUTAGE), [])

    def test_outage_is_retried_until_delivered(self):
        for _ in range(3):
            self.assertEqual(self.run_workflow(OUTAGE, discord=500), [])
        self.assert_sent(self.run_workflow(OUTAGE), "FAILED")

    def test_undelivered_recovery_is_sent_on_the_next_run(self):
        self.assert_sent(self.run_workflow(OUTAGE), "FAILED")
        self.assertEqual(self.run_workflow({}, discord=500), [])
        self.assert_sent(self.run_workflow({}), "RESOLVED")
        self.assertEqual(self.run_workflow({}), [])

    def test_only_changes_are_reported(self):
        self.assertEqual(self.run_workflow({}), [])
        self.assertEqual(self.run_workflow({}), [])
        self.assert_sent(self.run_workflow(OUTAGE), "FAILED")
        self.assertEqual(self.run_workflow(OUTAGE), [])
        self.assert_sent(self.run_workflow({}), "RESOLVED")

    def test_outage_is_reported_when_the_previous_result_is_unknown(self):
        self.server.api_down = True
        self.assert_sent(self.run_workflow(OUTAGE), "FAILED")
        self.assertEqual(self.run_workflow({}), [])

    def test_message_mentions_nobody(self):
        self.run_workflow(OUTAGE)
        _, agent, body = self.server.posts[0]
        self.assertEqual(agent, "giki-wallet-probe")
        self.assertEqual(body["allowed_mentions"], {"parse": []})

    def test_step_names_match_the_workflow(self):
        workflow = (ROOT / ".github/workflows/site-probe.yml").read_text(encoding="utf-8")
        for name in ("Check the site", "Tell Discord"):
            self.assertIn(f"- name: {name}\n", workflow)
            self.assertIn(f'"{name}"', PROBE.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
