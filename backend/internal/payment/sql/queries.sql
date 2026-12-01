-- name: CreateGatewayTransaction :one
INSERT INTO giki_wallet.gateway_transactions(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount)
VALUES ($1, $2,$3,$4, $5, $6, $7)
RETURNING *;

-- name: UpdateGatewayTransactionStatus :one
-- Prevents overwriting terminal SUCCESS and prevents downgrading SUCCESS/FAILED without gateway recovery rules.
UPDATE giki_wallet.gateway_transactions 
SET status = sqlc.arg('status')::current_status, 
    gateway_message = sqlc.narg('gateway_message'), 
    gateway_status_code = sqlc.narg('gateway_status_code'),
    gateway_rrn = sqlc.narg('gateway_rrn'),
    raw_response = sqlc.narg('raw_response'),
    updated_at = NOW()
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND CASE status
    WHEN 'SUCCESS' THEN sqlc.arg('status')::current_status = 'SUCCESS'
    WHEN 'FAILED' THEN sqlc.arg('status')::current_status IN ('FAILED', 'SUCCESS')
    ELSE TRUE
  END
RETURNING *;




-- name: GetByIdempotencyKey :one

SELECT * FROM giki_wallet.gateway_transactions
WHERE idempotency_key = $1;

-- name: GetPendingTransaction :one

SELECT * FROM giki_wallet.gateway_transactions
WHERE user_id = $1
    AND status IN ('PENDING', 'UNKNOWN')
LIMIT 1;    

-- name: GetTransactionByTxnRefNo :one

SELECT * from giki_wallet.gateway_transactions
WHERE txn_ref_no = $1;

-- name: GetTransactionByTxnRefNoForUpdate :one
SELECT * FROM giki_wallet.gateway_transactions
WHERE txn_ref_no = $1
FOR UPDATE;

--- update polling status

-- name: UpdatePollingStatus :one
UPDATE giki_wallet.gateway_transactions
SET is_polling = TRUE,
    polling_started_at = NOW(),
    polling_owner_id = gen_random_uuid(),
    updated_at = NOW()
WHERE txn_ref_no = $1 AND is_polling = FALSE
RETURNING *;

-- name: TouchPollingLease :exec
-- Renews the polling lease while a poller is actively running (see pollingLeaseSeconds in payment service).
UPDATE giki_wallet.gateway_transactions
SET polling_started_at = NOW(),
    updated_at = NOW()
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND is_polling = TRUE
  AND polling_owner_id = sqlc.arg('polling_owner_id');

-- name: ClearPollingStatus :exec
-- Unconditional clear (terminal finalization); drops any active poller identity.
UPDATE giki_wallet.gateway_transactions
SET is_polling = FALSE,
    polling_started_at = NULL,
    polling_owner_id = NULL,
    updated_at = NOW()
WHERE txn_ref_no = $1;

-- name: ClearPollingStatusForOwner :exec
UPDATE giki_wallet.gateway_transactions
SET is_polling = FALSE,
    polling_started_at = NULL,
    polling_owner_id = NULL,
    updated_at = NOW()
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND polling_owner_id = sqlc.arg('polling_owner_id');

-- name: ClearExpiredPollingLocks :exec
-- Clears polling locks whose lease expired (crashed poller or rolled-back finalization while is_polling stayed true).
-- Interval must match payment.pollingLeaseSeconds (150s).
-- When polling_started_at is NULL, updated_at is used as a conservative fallback (see stale-pending queries).
UPDATE giki_wallet.gateway_transactions
SET is_polling = FALSE,
    polling_started_at = NULL,
    polling_owner_id = NULL,
    updated_at = NOW()
WHERE is_polling = TRUE
  AND (
    (polling_started_at IS NOT NULL AND polling_started_at < NOW() - INTERVAL '150 seconds')
    OR (polling_started_at IS NULL AND updated_at < NOW() - INTERVAL '150 seconds')
  );

-- =============================================================================
-- AUDIT LOG QUERIES
-- =============================================================================

-- name: CreateAuditLog :one
INSERT INTO giki_wallet.payment_audit_log (
    event_type, raw_payload, txn_ref_no, gateway_ref, user_id
) VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: MarkAuditProcessed :exec
UPDATE giki_wallet.payment_audit_log
SET processed = TRUE, processed_at = NOW()
WHERE id = $1;

-- name: MarkAuditFailed :exec
UPDATE giki_wallet.payment_audit_log
SET process_error = $2, retry_count = retry_count + 1
WHERE id = $1;

-- name: GetUnprocessedAudits :many
SELECT * FROM giki_wallet.payment_audit_log
WHERE processed = FALSE AND event_type = $1
ORDER BY received_at
LIMIT $2;

-- name: GetGatewayTransactions :many
SELECT 
    gt.txn_ref_no,
    gt.user_id,
    u.name as user_name,
    u.email as user_email,
    gt.amount,
    gt.status,
    gt.payment_method,
    gt.created_at,
    gt.updated_at,
    gt.bill_ref_id,
    gt.gateway_message,
    gt.gateway_status_code,

    COUNT(*) OVER() as total_count,
    SUM(CASE WHEN gt.status = 'SUCCESS' THEN gt.amount ELSE 0 END) OVER() as total_amount
FROM giki_wallet.gateway_transactions gt

JOIN giki_wallet.users u ON gt.user_id = u.id
WHERE 
    (COALESCE(sqlc.narg('status')::text, '') = '' OR gt.status::text = sqlc.narg('status')::text)
    AND (
        COALESCE(sqlc.narg('payment_method')::text, '') = '' OR 
        gt.payment_method = sqlc.narg('payment_method')
    )
    AND gt.created_at >= sqlc.arg('start_date')
    AND gt.created_at <= sqlc.arg('end_date')
    AND (
        sqlc.arg('search')::text = '' OR
        gt.txn_ref_no ILIKE '%' || sqlc.arg('search')::text || '%' OR
        gt.bill_ref_id ILIKE '%' || sqlc.arg('search')::text || '%' OR
        u.name ILIKE '%' || sqlc.arg('search')::text || '%' OR
        u.email ILIKE '%' || sqlc.arg('search')::text || '%'
    )
ORDER BY gt.created_at DESC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: ForceUpdateGatewayTransactionStatus :one
UPDATE giki_wallet.gateway_transactions
SET status = sqlc.arg('status')::current_status
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
RETURNING *;



-- name: GetGatewayTransactionsForExport :many
SELECT 
    gt.txn_ref_no,
    gt.user_id,
    u.name as user_name,
    u.email as user_email,
    gt.amount,
    gt.status,
    gt.payment_method,
    gt.created_at,
    gt.updated_at,
    gt.bill_ref_id,
    gt.gateway_message,
    gt.gateway_status_code,

    COUNT(*) OVER() as total_count,
    SUM(CASE WHEN gt.status = 'SUCCESS' THEN gt.amount ELSE 0 END) OVER() as total_amount
FROM giki_wallet.gateway_transactions gt

JOIN giki_wallet.users u ON gt.user_id = u.id
WHERE 
    (COALESCE(sqlc.narg('status')::text, '') = '' OR gt.status::text = sqlc.narg('status')::text)
    AND (
        COALESCE(sqlc.narg('payment_method')::text, '') = '' OR 
        gt.payment_method = sqlc.narg('payment_method')
    )
    AND gt.created_at >= sqlc.arg('start_date')
    AND gt.created_at <= sqlc.arg('end_date')
    AND (
        sqlc.arg('search')::text = '' OR
        gt.txn_ref_no ILIKE '%' || sqlc.arg('search')::text || '%' OR
        gt.bill_ref_id ILIKE '%' || sqlc.arg('search')::text || '%' OR
        u.name ILIKE '%' || sqlc.arg('search')::text || '%' OR
        u.email ILIKE '%' || sqlc.arg('search')::text || '%'
    )
ORDER BY gt.created_at DESC;

-- name: GetAuditLogsByTxn :many
SELECT * FROM giki_wallet.payment_audit_log
WHERE txn_ref_no = $1
ORDER BY received_at DESC;

-- name: GetGatewayTransactionByRefDetailed :one
SELECT 
    gt.txn_ref_no,
    gt.user_id,
    u.name as user_name,
    u.email as user_email,
    gt.amount,
    gt.status,
    gt.payment_method,
    gt.created_at,
    gt.updated_at,
    gt.bill_ref_id,
    gt.gateway_message,
    gt.gateway_status_code
FROM giki_wallet.gateway_transactions gt
JOIN giki_wallet.users u ON gt.user_id = u.id
WHERE gt.txn_ref_no = $1;

-- name: GetStalePendingTransactions :many
-- Fetch PENDING/UNKNOWN transactions between 3 minutes and 24 hours old,
-- not currently being polled, and not already having a pending RECONCILE_PAYMENT job.
SELECT gt.* FROM giki_wallet.gateway_transactions gt
WHERE gt.status IN ('PENDING', 'UNKNOWN')
  AND (
    gt.is_polling = FALSE
    OR (
      gt.is_polling = TRUE
      AND (
        (gt.polling_started_at IS NOT NULL AND gt.polling_started_at < NOW() - INTERVAL '150 seconds')
        OR (gt.polling_started_at IS NULL AND gt.updated_at < NOW() - INTERVAL '150 seconds')
      )
    )
  )
  AND gt.created_at < NOW() - INTERVAL '3 minutes'
  AND gt.created_at > NOW() - INTERVAL '24 hours'
  AND NOT EXISTS (
    SELECT 1 FROM giki_wallet.jobs j
    WHERE j.job_type = 'RECONCILE_PAYMENT'
      AND j.status = 'PENDING'
      AND j.payload::jsonb->>'txn_ref_no' = gt.txn_ref_no
  )
ORDER BY gt.created_at ASC;

-- name: MarkStalePendingGatewayReview :exec
-- Flag long-unresolved PENDING/UNKNOWN rows for admin attention without asserting gateway failure.
UPDATE giki_wallet.gateway_transactions
SET gateway_message = 'Payment unresolved for 24+ hours — needs JazzCash verification (status unchanged)',
    gateway_status_code = 'STALE_REVIEW',
    updated_at = NOW()
WHERE status IN ('PENDING', 'UNKNOWN')
  AND (
    is_polling = FALSE
    OR (
      is_polling = TRUE
      AND (
        (polling_started_at IS NOT NULL AND polling_started_at < NOW() - INTERVAL '150 seconds')
        OR (polling_started_at IS NULL AND updated_at < NOW() - INTERVAL '150 seconds')
      )
    )
  )
  AND created_at < NOW() - INTERVAL '24 hours'
  AND COALESCE(gateway_status_code, '') <> 'STALE_REVIEW';

-- name: GetSuccessfulGatewayMissingDepositRefNos :many
-- SUCCESS gateway rows with no matching JAZZCASH_DEPOSIT ledger header (orphaned credits).
SELECT gt.txn_ref_no
FROM giki_wallet.gateway_transactions gt
WHERE gt.status = 'SUCCESS'
  AND gt.created_at > NOW() - INTERVAL '90 days'
  AND NOT EXISTS (
    SELECT 1 FROM giki_wallet.transactions t
    WHERE t.type = 'JAZZCASH_DEPOSIT' AND t.reference_id = gt.txn_ref_no
  )
  AND NOT EXISTS (
    SELECT 1 FROM giki_wallet.jobs j
    WHERE j.job_type = 'RECONCILE_PAYMENT'
      AND j.status = 'PENDING'
      AND j.payload::jsonb->>'txn_ref_no' = gt.txn_ref_no
  )
ORDER BY gt.created_at ASC
LIMIT 200;