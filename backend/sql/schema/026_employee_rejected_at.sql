-- +goose Up
ALTER TABLE giki_wallet.employee_profiles
    ADD COLUMN IF NOT EXISTS rejected_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_employee_profiles_rejected_at
    ON giki_wallet.employee_profiles (rejected_at)
    WHERE rejected_at IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS giki_wallet.idx_employee_profiles_rejected_at;
ALTER TABLE giki_wallet.employee_profiles
    DROP COLUMN IF EXISTS rejected_at;