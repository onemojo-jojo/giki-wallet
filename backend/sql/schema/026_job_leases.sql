-- +goose Up
-- Rollout: apply this migration before deploying lease-aware workers; drain legacy workers first.
-- See backend/internal/worker/ROLLOUT.md.
ALTER TABLE giki_wallet.jobs
    ADD COLUMN locked_by TEXT,
    ADD COLUMN locked_until TIMESTAMPTZ;

UPDATE giki_wallet.jobs
SET locked_until = updated_at + INTERVAL '2 minutes'
WHERE status = 'PROCESSING' AND locked_until IS NULL;

CREATE INDEX idx_jobs_stale_processing
    ON giki_wallet.jobs (locked_until)
    WHERE status = 'PROCESSING';

-- +goose Down
DROP INDEX IF EXISTS idx_jobs_stale_processing;

ALTER TABLE giki_wallet.jobs
    DROP COLUMN IF EXISTS locked_until,
    DROP COLUMN IF EXISTS locked_by;