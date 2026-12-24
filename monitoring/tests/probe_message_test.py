"""When the outside probe posts to Discord, and what it sends."""
import json
import os
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "probe"))
import probe  # noqa: E402

FAILED = {"readiness": "HTTP 503"}


class MessageTest(unittest.TestCase):
    def test_only_changes_are_reported(self):
        self.assertIn("readiness: HTTP 503", probe.message(FAILED, "success"))
        self.assertIn("FAILED", probe.message(FAILED, ""))
        self.assertIsNone(probe.message(FAILED, "failure"))
        self.assertIn("RESOLVED", probe.message({}, "failure"))
        self.assertIsNone(probe.message({}, "success"))
        self.assertIsNone(probe.message({}, ""))

    def test_post_retries_and_mentions_nobody(self):
        received, replies = [], [500, 204]

        class Discord(BaseHTTPRequestHandler):
            def do_POST(self):
                received.append((self.headers["User-Agent"], json.loads(self.rfile.read(int(self.headers["Content-Length"])))))
                self.send_response(replies.pop(0))
                self.end_headers()

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Discord)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.assertTrue(probe.post(f"http://127.0.0.1:{server.server_port}/", "text"))
        self.assertEqual(len(received), 2)
        self.assertEqual(received[1][0], "giki-wallet-probe")
        self.assertEqual(received[1][1]["allowed_mentions"], {"parse": []})


if __name__ == "__main__":
    unittest.main()
