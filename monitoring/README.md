# Monitoring

A separate Compose project that alerts a private Discord channel. `deploy.sh` does not manage it, and stopping it does not affect the application.

```
backend, postgres-exporter, node-exporter
        | scraped every 15 s
    Prometheus --alerts--> Alertmanager --> Discord
                                  |
                                  +-- ping every minute --> external heartbeat monitor --> email or phone
```

The external monitor runs outside the server and alerts when pings stop. That covers a dead server, Prometheus or Alertmanager. Pings also stop when Discord delivery fails, because Discord cannot report that itself.

| File | Purpose |
|---|---|
| `alerts.yml` | Alert rules |
| `alertmanager.yml` | Grouping, repeats, inhibition and receivers |
| `RUNBOOKS.md` | What to do for each alert |
| `sql/create_monitoring_role.sql` | Read-only database login for the exporter |
| `tests/` | Rule tests and a delivery test against a mock Discord |

## Install

An authorized operator does this on the server. Merging to `main` does **not** install or update it.

1. **Copy this folder** to its own directory, such as `/opt_2/giki-wallet-monitoring`, not inside the deployment folder.
2. **Remove the old copies.** If the production Compose file has `prometheus`, `postgres-exporter` or `node-exporter`, run `docker compose rm -sf prometheus postgres-exporter node-exporter` there and delete those three services from it. The old `prometheus_data` volume keeps past metrics until you remove it.
3. **Create the database login** with `sql/create_monitoring_role.sql`, then set a new random password with `\password giki_monitor`. `pg_stat_statements` must be enabled (migration 024 and `shared_preload_libraries`).
4. **Create a Discord webhook** in a private channel.
5. **Create the heartbeat check** at a hosted service that alerts when pings stop and accepts `POST` (Healthchecks.io, for example). Use a period of 1 minute and a grace time of 5 minutes. Have it notify by email or phone, not only Discord.
6. **Write the secrets.** Type each value at the prompt so that it stays out of the shell history:

   ```bash
   sudo install -d -m 700 secrets
   for name in discord_webhook_url heartbeat_url postgres_password; do
     read -rsp "$name: " value; echo
     printf %s "$value" | sudo install -m 400 -o 65534 -g 65534 /dev/stdin "secrets/$name"
   done; unset value
   ```

   The containers run as uid 65534, so the files must belong to it.
7. **Set `.env`** from `.env.example`.
8. **Start:** `docker compose up -d`

## Verify

- Every target is up at `127.0.0.1:9090/targets`, through an SSH tunnel.
- Send a test alert. It arrives in about 10 seconds, and its recovery about two minutes later:

  ```bash
  docker compose exec alertmanager amtool --alertmanager.url=http://127.0.0.1:9093 alert add InstallTest severity=critical component=monitoring \
    --annotation='summary="Installation test"' --annotation='description="Ignore"' --end="$(date -u -d '+1 minute' +%Y-%m-%dT%H:%M:%SZ)"
  ```

- `docker compose stop prometheus`, wait for the external monitor to notify you (about 10 minutes), then start it. Repeat with `alertmanager`.
- From outside the server, ports 9090 and 9093 must refuse connections.

## Operate

- **Apply changes:** copy the files, then `docker compose up -d --force-recreate prometheus alertmanager`.
- **Change a webhook:** write the secret file again as in step 6, then `docker compose up -d --force-recreate alertmanager`. Delete the old webhook in Discord.
- **Turn off:** `docker compose down`. Pause the heartbeat check first. Add `-v` only to delete stored metrics and silences.
- **Application network:** Prometheus and the exporter join it, so `docker compose down` in the deployment folder cannot remove the network while monitoring runs. `deploy.sh` never does this.

## Test

```bash
docker run --rm -v "$PWD/monitoring:/m:ro" --entrypoint promtool prom/prometheus:v3.15.1 test rules /m/tests/alerts_test.yml
monitoring/tests/delivery_test.sh
```

## Not covered yet

Payments, worker progress, container restarts, failed deployments, TLS expiry, backups and frontend errors have no alerts. Public site checks and a readiness endpoint come next.
