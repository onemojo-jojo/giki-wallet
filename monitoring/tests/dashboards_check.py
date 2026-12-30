"""Runs inside dashboards_test.sh, next to Grafana and Prometheus."""
import base64
import glob
import json
import pathlib
import re
import time
import urllib.error
import urllib.parse
import urllib.request

LOGIN = "Basic " + base64.b64encode(b"admin:mock-password").decode()


def get(url, auth=None):
    request = urllib.request.Request(url, headers={"Authorization": auth} if auth else {})
    try:
        with urllib.request.urlopen(request, timeout=10) as response:
            return response.status, json.load(response)
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode()


for url in ("http://grafana:3000/api/health", "http://prometheus:9090/api/v1/status/buildinfo"):
    for attempt in range(60):
        try:
            if get(url)[0] == 200:
                break
        except OSError:
            pass
        time.sleep(1)
    else:
        raise SystemExit(f"FAIL: {url} did not start")

for auth in (None, "Basic " + base64.b64encode(b"admin:admin").decode()):
    assert get("http://grafana:3000/api/search", auth)[0] == 401, "dashboards are open without the password"
print("ok: dashboards need the password")

files = {d["uid"]: d for d in (json.load(open(f)) for f in glob.glob("/m/grafana/dashboards/*.json"))}
found = {d["uid"] for d in get("http://grafana:3000/api/search?type=dash-db", LOGIN)[1]}
assert files and found == set(files), f"expected {set(files)}, Grafana has {found}"
status, answer = get("http://grafana:3000/api/datasources/uid/prometheus/health", LOGIN)
assert status == 200, f"Grafana does not reach Prometheus: {answer}"
print(f"ok: Grafana loaded {len(found)} dashboards and reaches Prometheus")

# giki_ metrics must exist in the backend or the host scripts.
source = "".join(p.read_text() for p in pathlib.Path("/backend").rglob("*.go"))
source += "".join(p.read_text() for p in pathlib.Path("/m/host").glob("*.sh"))
queries = 0
for uid, dashboard in files.items():
    for panel in dashboard["panels"]:
        for target in panel.get("targets", []):
            name, expr = f'{uid}, "{panel["title"]}"', target["expr"]
            assert target["datasource"]["uid"] == "prometheus", name
            for metric in re.findall(r"\bgiki_[a-z0-9_]+", expr):
                known = re.sub(r"_bucket$", "", metric)
                assert re.search(rf"\b{known}\b", source), f"{name}: unknown metric {metric}"
            query = urllib.parse.urlencode({"query": expr.replace("$__rate_interval", "1m")})
            status, answer = get(f"http://prometheus:9090/api/v1/query?{query}")
            assert status == 200, f"{name}: {answer}"
            queries += 1
print(f"ok: {queries} queries are valid")
