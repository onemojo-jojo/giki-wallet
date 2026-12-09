-- +goose NO TRANSACTION

-- +goose Up

-- Pre-deployment verification (run manually before deploy):
--   SELECT token_hash, COUNT(*)
--   FROM giki_wallet.refresh_tokens
--   GROUP BY token_hash
--   HAVING COUNT(*) > 1;

-- Remove invalid index left by a failed CREATE INDEX CONCURRENTLY (no-op when missing or valid).
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        JOIN pg_index i ON i.indexrelid = c.oid
        WHERE n.nspname = 'giki_wallet'
            AND c.relname = 'idx_refresh_tokens_token_hash_unique'
            AND NOT i.indisvalid
    ) THEN
        EXECUTE 'DROP INDEX giki_wallet.idx_refresh_tokens_token_hash_unique';
    END IF;
END $$;
-- +goose StatementEnd

CREATE UNIQUE INDEX CONCURRENTLY idx_refresh_tokens_token_hash_unique
ON giki_wallet.refresh_tokens (token_hash);

-- +goose Down

DROP INDEX CONCURRENTLY IF EXISTS giki_wallet.idx_refresh_tokens_token_hash_unique;