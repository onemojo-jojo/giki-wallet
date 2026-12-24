"""Checks the public site from outside the server. Standard library only.

    PROBE_URL=https://example.org python3 probe.py

Exits 1 if a check fails. With DISCORD_WEBHOOK_URL set, it posts when the result
changes from PREVIOUS_RESULT (the conclusion of the previous GitHub Actions run).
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
HEADERS = {"User-Agent": "giki-wallet-probe"}  # Discord rejects urllib's default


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


def message(failures, previous):
    """The Discord text, or None if the result has not changed."""
    if failures and previous != "failure":
        lines = [f"- {name}: {reason}" for name, reason in failures.items()]
        return "**[OUTSIDE CHECK FAILED]** The public site is not healthy.\n" + "\n".join(lines)
    if not failures and previous == "failure":
        return "**[OUTSIDE CHECK RESOLVED]** The public site is healthy again."
    return None


def post(webhook, text):
    body = json.dumps({"username": "GIKI Wallet outside check", "content": text, "allowed_mentions": {"parse": []}})
    request = urllib.request.Request(webhook, body.encode(), {**HEADERS, "Content-Type": "application/json"})
    for attempt in range(3):
        try:
            urllib.request.urlopen(request, timeout=TIMEOUT).close()
            return True
        except (OSError, ValueError) as error:
            print(f"Discord post failed ({type(error).__name__})")
            time.sleep(attempt * 5)
    return False


def main():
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
    text = message(failures, os.environ.get("PREVIOUS_RESULT", ""))
    webhook = os.environ.get("DISCORD_WEBHOOK_URL")
    delivered = not (text and webhook) or post(webhook, text)
    sys.exit(1 if failures or not delivered else 0)


if __name__ == "__main__":
    main()
