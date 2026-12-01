-- +goose up
ALTER TABLE giki_wallet.gateway_transactions
    ADD COLUMN IF NOT EXISTS polling_started_at TIMESTAMPTZ;

UPDATE giki_wallet.gateway_transactions
SET polling_started_at = updated_at
WHERE is_polling = TRUE AND polling_started_at IS NULL;

-- +goose down
ALTER TABLE giki_wallet.gateway_transactions
    DROP COLUMN IF EXISTS polling_started_at;