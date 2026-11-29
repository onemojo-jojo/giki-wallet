-- +goose Up
CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_employee_rejection_rejected_user_id
    ON giki_wallet.jobs ((payload->>'rejected_user_id'))
    WHERE job_type = 'SEND_EMPLOYEE_REJECTED_EMAIL'
      AND COALESCE(payload->>'rejected_user_id', '') <> '';

-- +goose Down
DROP INDEX IF EXISTS giki_wallet.idx_jobs_employee_rejection_rejected_user_id;