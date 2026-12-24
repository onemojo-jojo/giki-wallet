"""Checks the public site from outside the server. Standard library only.

    PROBE_URL=https://example.org python3 probe.py

Exits 1 if a check fails. The GitHub workflow then runs "probe.py notify", which
posts to Discord when the result changes or the previous message was not delivered.
Output is public in CI logs, so it never includes response bodies or the webhook.
"""
import json
import os
import re
import socket
import ssl
import sys
import time
import urllib.error
import urllib.request
from urllib.parse import urljoin, urlsplit

TIMEOUT = 10
MIN_CERT_DAYS = 7
ATTEMPTS = int(os.environ.get("PROBE_ATTEMPTS", "3"))
RETRY_DELAY = float(os.environ.get("PROBE_RETRY_DELAY", "20"))
POST_RETRY_DELAY = float(os.environ.get("PROBE_POST_RETRY_DELAY", "5"))
HEADERS = {"User-Agent": "giki-wallet-probe"}  # Discord rejects urllib's default
# Step names in .github/workflows/site-probe.yml. The next run reads their results.
CHECK_STEP = "Check the site"
NOTIFY_STEP = "Tell Discord"


class CheckFailed(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def fetch(url, content_type):
    opener = urllib.request.build_opener(NoRedirect)
    try:
        with opener.open(urllib.request.Request(url, headers=HEADERS), timeout=TIMEOUT) as response:
            actual = response.headers.get_content_type()
            if actual not in content_type:
                raise CheckFailed(f"unexpected content type {actual}")
            return response.read(5_000_000).decode("utf-8", "replace")
    except urllib.error.HTTPError as error:
        raise CheckFailed(f"HTTP {error.code}") from None
    except (OSError, ValueError) as error:
        raise CheckFailed(f"no valid response ({type(error).__name__})") from None


def check_certificate(base):
    host, port = urlsplit(base).hostname, urlsplit(base).port or 443
    try:
        with socket.create_connection((host, port), TIMEOUT) as raw:
            with ssl.create_default_context().wrap_socket(raw, server_hostname=host) as tls:
                expiry = ssl.cert_time_to_seconds(tls.getpeercert()["notAfter"])
    except ssl.SSLCertVerificationError as error:
        raise CheckFailed(f"certificate rejected ({error.verify_message})") from None
    except OSError as error:
        raise CheckFailed(f"cannot connect ({type(error).__name__})") from None
    days = (expiry - time.time()) / 86400
    if days < MIN_CERT_DAYS:
        raise CheckFailed(f"certificate expires in {days:.0f} days")


def check_frontend(base):
    page = fetch(base, {"text/html"})
    if '<div id="root">' not in page:
        raise CheckFailed("the page is not the app")
    # The build names its bundle by content, so a stale page points at a missing file.
    script = re.search(r'<script type="module"[^>]* src="([^"]+)"', page)
    if not script:
        raise CheckFailed("the page has no app script")
    if not fetch(urljoin(base, script[1]), {"text/javascript", "application/javascript"}).strip():
        raise CheckFailed("the app script is empty")


def check_readiness(base):
    try:
        ready = json.loads(fetch(urljoin(base, "/api/ready"), {"application/json"})) == {"status": "ready"}
    except json.JSONDecodeError:
        ready = False
    if not ready:
        raise CheckFailed("unexpected answer")


CHECKS = {"certificate": check_certificate, "frontend": check_frontend, "readiness": check_readiness}


def run_checks(base):
    failures = {}
    for name, check in CHECKS.items():
        try:
            check(base)
        except CheckFailed as error:
            failures[name] = str(error)
    return failures


def previous_outcomes():
    """The conclusions of the previous run's check and notify steps, "" if unknown."""
    api = f"{os.environ['GITHUB_API_URL']}/repos/{os.environ['GITHUB_REPOSITORY']}/actions"
    headers = {**HEADERS, "Authorization": f"Bearer {os.environ['GH_TOKEN']}"}

    def get(path):
        with urllib.request.urlopen(urllib.request.Request(api + path, headers=headers), timeout=TIMEOUT) as response:
            return json.load(response)

    try:
        runs = get("/workflows/site-probe.yml/runs?status=completed&per_page=1")["workflow_runs"]
        jobs = get(f"/runs/{runs[0]['id']}/jobs")["jobs"] if runs else []
    except (OSError, ValueError, KeyError) as error:
        print(f"previous result unknown ({type(error).__name__})")
        return "", ""
    steps = {step["name"]: step["conclusion"] or "" for job in jobs for step in job["steps"]}
    return steps.get(CHECK_STEP, ""), steps.get(NOTIFY_STEP, "")


def message(failures, previous_check, previous_notify):
    """The Discord text, or None if the previous run already delivered this result."""
    changed = bool(failures) != (previous_check == "failure")
    if not changed and previous_notify != "failure":
        return None
    if failures:
        lines = [f"- {name}: {reason}" for name, reason in failures.items()]
        return "**[OUTSIDE CHECK FAILED]** The public site is not healthy.\n" + "\n".join(lines)
    return "**[OUTSIDE CHECK RESOLVED]** The public site is healthy again."


def post(webhook, text):
    body = json.dumps({"username": "GIKI Wallet outside check", "content": text, "allowed_mentions": {"parse": []}})
    request = urllib.request.Request(webhook, body.encode(), {**HEADERS, "Content-Type": "application/json"})
    for attempt in range(3):
        try:
            urllib.request.urlopen(request, timeout=TIMEOUT).close()
            return True
        except (OSError, ValueError) as error:
            print(f"Discord post failed ({type(error).__name__})")
            time.sleep(attempt * POST_RETRY_DELAY)
    return False


def check():
    base = os.environ["PROBE_URL"].rstrip("/") + "/"
    if urlsplit(base).scheme != "https":
        sys.exit("PROBE_URL must start with https://")
    for attempt in range(ATTEMPTS):
        # A deployment restarts nginx, so one failed round is not an outage.
        if attempt:
            time.sleep(RETRY_DELAY)
        failures = run_checks(base)
        if not failures:
            break
    for name in CHECKS:
        print(f"{name}: {'FAILED, ' + failures[name] if name in failures else 'ok'}")
    if "RESULT_FILE" in os.environ:
        with open(os.environ["RESULT_FILE"], "w") as file:
            json.dump(failures, file)
    sys.exit(1 if failures else 0)


def notify():
    webhook = os.environ.get("DISCORD_WEBHOOK_URL")
    if not webhook:
        print("DISCORD_WEBHOOK_URL is not set")
        return
    with open(os.environ["RESULT_FILE"]) as file:
        text = message(json.load(file), *previous_outcomes())
    # Failing this step makes the next run send the message again.
    if text and not post(webhook, text):
        sys.exit(1)
    print("message sent" if text else "nothing new to send")


if __name__ == "__main__":
    notify() if sys.argv[1:] == ["notify"] else check()
