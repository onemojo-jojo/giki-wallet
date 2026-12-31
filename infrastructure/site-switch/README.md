# Site switch

Lets the owner close and open the site remotely by editing a small text file. Once a minute, `site-switch.sh` reads the file and gives nginx either the normal site or the closed page. `deploy.sh` reloads nginx every two minutes, which puts the change into effect.

| The file says | Result |
|---|---|
| `AUTH`, `AUTHORIZED` or `OPEN` | Opens the site at the next reading |
| `MAINTENANCE`, `CLOSED`, `VOID` or `NOT-AUTHORIZED` | Closes the site after three readings in a row |
| Anything else, an error page, or no answer | **The site stays as it is** |

Upper and lower case and spaces do not matter. After a restart without an answer, the site stays as it was. While it is closed, the API and the payment return page are closed too.

Two alerts report on it: `SiteClosed` and `SiteSwitchUnreadable` ([runbooks](../../monitoring/RUNBOOKS.md#siteclosed)).

## Install

Merging to `main` does **not** install it. The script runs in the `metrics` service, which exists only in the server's own Compose file, and the closed page and nginx files are on the server too. `/var/lib/giki-monitoring` must exist, see the [monitoring README](../../monitoring/README.md#host-status-script).

1. Add the addresses to the server's `.env`. Never put them in this public repository:

   ```
   SITE_SWITCH_URL=<raw address of the file>
   SITE_SWITCH_HEARTBEAT_URL=<optional, pinged while the file says that the site is open>
   ```
2. In the server's Compose file, add this to the `metrics` service:

   ```yaml
       environment:
         SITE_SWITCH_URL: ${SITE_SWITCH_URL:-}
         SITE_SWITCH_HEARTBEAT_URL: ${SITE_SWITCH_HEARTBEAT_URL:-}
   ```

   Add one line to its existing `volumes`: `- /var/lib/giki-monitoring:/metrics`
3. Check it with `docker compose config --quiet`.
4. Keep a copy of the server's `scripts/aggregator.sh`, then replace it with `site-switch.sh`.
5. `docker compose up -d --no-deps --force-recreate metrics`, then `docker logs giki_wallet_metrics`. It must say `Switch: open`.
6. Only then update the monitoring files, or `SiteSwitchUnreadable` fires.

To go back, restore the old script and recreate the service.

## Test

`bash test.sh` needs Docker. It covers failed downloads, error pages, unknown words, restarts and real closures.
