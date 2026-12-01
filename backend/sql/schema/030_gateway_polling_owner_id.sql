-- +goose up
ALTER TABLE giki_wallet.gateway_transactions
    ADD COLUMN IF NOT EXISTS polling_owner_id UUID;

-- Assign distinct owner ids for rows that already hold a polling lock.
UPDATE giki_wallet.gateway_transactions
SET polling_owner_id = gen_random_uuid()
WHERE is_polling = TRUE AND polling_owner_id IS NULL;

-- +goose down
ALTER TABLE giki_wallet.gateway_transactions
    DROP COLUMN IF EXISTS polling_owner_id;