-- +goose Up
CREATE TABLE giki_wallet.employee_rejection_notifications (
    rejected_user_id UUID PRIMARY KEY,
    email VARCHAR(254) NOT NULL,
    name VARCHAR(150) NOT NULL,
    delivery_status VARCHAR(20) NOT NULL DEFAULT 'PENDING',
    active_job_id UUID,
    last_error TEXT,
    sent_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_employee_rejection_delivery_status
        CHECK (delivery_status IN ('PENDING', 'PROCESSING', 'SENT', 'FAILED'))
);

CREATE INDEX IF NOT EXISTS idx_employee_rejection_notifications_status
    ON giki_wallet.employee_rejection_notifications (delivery_status);

-- +goose Down
DROP TABLE IF EXISTS giki_wallet.employee_rejection_notifications;