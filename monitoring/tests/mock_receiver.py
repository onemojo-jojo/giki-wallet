"""Stand-in for Discord and the external heartbeat monitor. Used only by tests.

GET /state returns what was received; GET /discord-status/<code> sets the reply.
"""
import json
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

state = {"discord": [], "heartbeats": [], "discord_status": 204}


class Handler(BaseHTTPRequestHandler):
    def reply(self, status, body=b""):
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path.startswith("/discord-status/"):
            state["discord_status"] = int(self.path.rsplit("/", 1)[1])
        self.reply(200, json.dumps({**state, "now": time.time()}).encode())

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.path.startswith("/heartbeat/"):
            state["heartbeats"].append(time.time())
            return self.reply(200)
        status = state["discord_status"]
        state["discord"].append({"status": status, "body": body})
        self.reply(status, b"" if status == 204 else b'{"message": "mock error"}')

    def log_message(self, *args):
        pass


ThreadingHTTPServer(("", 9000), Handler).serve_forever()
