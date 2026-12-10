# Job worker lease rollout (migration 026)

## Required order

1. Apply Goose migration `026_job_leases.sql` to the target database.
2. Drain and stop **all** running worker processes that use the pre-lease `FetchNextJob` SQL (no `locked_by` / `locked_until` updates).
3. Deploy the lease-aware application binary.

Do **not** run lease-aware workers against a database that has not applied migration 026.

## Mixed-version operation

Mixed-version operation is **not** supported:

- Legacy binaries claim `PROCESSING` rows without setting lease columns (nullable `locked_by` / `locked_until`).
- Lease-aware binaries depend on those fields for renewal, ownership fencing, and stale recovery timing.
- Concurrent old and new workers can break ownership assumptions even though SQL columns exist.

## Recovery of legacy and stranded rows

- Migration backfill sets `locked_until = updated_at + 2 minutes` for existing `PROCESSING` rows.
- Reclaim moves rows to `PENDING` when `locked_until < NOW()`, or when `locked_until IS NULL` and `updated_at` is older than 10 minutes.
- After unclean process termination, leases expire; `ReclaimStaleProcessingJobs` returns jobs to `PENDING` for a surviving worker to claim.

Recovery is **at-least-once**; email and other non-idempotent handlers may duplicate external side effects.

## Worker PostgreSQL integration tests (CI)

The repository `.github/workflows/deploy.yml` does **not** run `go test` or provision Postgres. To run worker integration tests in CI you must add a **dedicated** service (not shared dev/production) and:

1. Apply Goose migrations **001 through 026** on that service.
2. Set environment variables on the test job:

| Variable | Purpose |
|----------|---------|
| `TEST_DATABASE_URL` | Postgres URL for the disposable instance only. |
| `WORKER_TEST_EXPECT_DATABASE` | Must equal `SELECT current_database()` for that URL. |
| `WORKER_TEST_EXPECT_USER` | Must equal `SELECT current_user` for that URL. |

If `WORKER_TEST_EXPECT_*` are omitted, tests default to `giki_wallet_issue47_test` / `giki_issue47` (local Issue #47 disposable DB). The harness always compares configured expectations to live `current_database()` / `current_user` before any `TRUNCATE`; `TEST_DATABASE_URL` alone does not bypass this check.