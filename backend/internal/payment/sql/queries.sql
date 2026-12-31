-- name: CreateGatewayTransaction :one
INSERT INTO giki_wallet.gateway_transactions(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount)
VALUES ($1, $2,$3,$4, $5, $6, $7)
RETURNING *;

-- name: UpdateGatewayTransactionStatus :execrows
-- Never downgrades a committed SUCCESS or a verified payment that still awaits its credit,
-- and only SUCCESS may replace FAILED; callers must treat 0 rows as a refused write.
-- updated_at also dates the polling lock, so status writes use clock_timestamp(): NOW() is
-- the transaction start and could move it back behind a lock taken while the write waited.
UPDATE giki_wallet.gateway_transactions 
SET status = sqlc.arg('status')::current_status, 
    gateway_message = sqlc.narg('gateway_message'), 
    gateway_status_code = sqlc.narg('gateway_status_code'),
    gateway_rrn = sqlc.narg('gateway_rrn'),
    raw_response = sqlc.narg('raw_response'),
    updated_at = clock_timestamp()
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND (
    sqlc.arg('status')::current_status = 'SUCCESS'
    OR (
      status <> 'SUCCESS'
      AND gateway_status_code IS DISTINCT FROM 'PAID_CREDIT_PENDING'
      AND (status <> 'FAILED' OR sqlc.arg('status')::current_status = 'FAILED')
    )
  );

-- name: MarkGatewayPaidCreditPending :execrows
-- Records that the gateway confirmed the payment although the wallet credit rolled back.
-- PENDING keeps the row in the stale sweep, including when it was FAILED before.
UPDATE giki_wallet.gateway_transactions
SET status = 'PENDING',
    gateway_message = 'Payment confirmed by the gateway; wallet credit pending',
    gateway_status_code = 'PAID_CREDIT_PENDING',
    gateway_rrn = sqlc.narg('gateway_rrn'),
    raw_response = sqlc.narg('raw_response'),
    updated_at = clock_timestamp()
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND status <> 'SUCCESS';




-- name: GetByIdempotencyKey :one

SELECT * FROM giki_wallet.gateway_transactions
WHERE idempotency_key = $1;

-- name: GetPendingTransaction :one

SELECT * FROM giki_wallet.gateway_transactions
WHERE user_id = $1
    AND status IN ('PENDING', 'UNKNOWN')
-- A paid but uncredited top-up comes first: it must block a new charge.
ORDER BY (gateway_status_code IS NOT DISTINCT FROM 'PAID_CREDIT_PENDING') DESC, created_at DESC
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
-- Takes the polling lock if it is free or abandoned. updated_at dates the lock: later
-- writes to the row can only extend it.
UPDATE giki_wallet.gateway_transactions
SET is_polling = TRUE,
    updated_at = clock_timestamp()
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND (
    is_polling = FALSE
    OR updated_at < clock_timestamp() - make_interval(secs => sqlc.arg('lease_seconds')::int)
  )
RETURNING *;

-- name: ReleasePollingLock :exec
-- Releases the lock its caller took at acquired_at. Nobody else can take the lock before
-- the lease ends, so refusing a later release protects a newer poller's lock.
UPDATE giki_wallet.gateway_transactions
SET is_polling = FALSE
WHERE txn_ref_no = sqlc.arg('txn_ref_no')
  AND clock_timestamp() < sqlc.arg('acquired_at')::timestamptz + make_interval(secs => sqlc.arg('lease_seconds')::int);

-- name: ClearPollingStatus :exec
-- Only for SUCCESS, which is final. A FAILED payment can return to PENDING and be polled
-- again, so clearing it here would let two pollers overlap.
UPDATE giki_wallet.gateway_transactions
SET is_polling = FALSE
WHERE txn_ref_no = $1;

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
-- Fetch PENDING/UNKNOWN transactions older than 3 minutes, not currently being polled
-- (a lock untouched for the whole lease belongs to a poller that died),
-- and not already having a pending or running RECONCILE_PAYMENT job. There is no upper age limit:
-- only a definitive gateway result may end recovery. After 24 hours a transaction is
-- retried at most every 6 hours so abandoned payments do not flood the gateway.
SELECT gt.* FROM giki_wallet.gateway_transactions gt
WHERE gt.status IN ('PENDING', 'UNKNOWN')
  AND (
    gt.is_polling = FALSE
    OR gt.updated_at < clock_timestamp() - make_interval(secs => sqlc.arg('lease_seconds')::int)
  )
  AND gt.created_at < NOW() - INTERVAL '3 minutes'
  AND NOT EXISTS (
    SELECT 1 FROM giki_wallet.jobs j
    WHERE j.job_type = 'RECONCILE_PAYMENT'
      AND j.payload::jsonb->>'txn_ref_no' = gt.txn_ref_no
      AND (
        j.status IN ('PENDING', 'PROCESSING')
        OR (gt.created_at < NOW() - INTERVAL '24 hours' AND j.created_at > NOW() - INTERVAL '6 hours')
      )
  )
ORDER BY gt.created_at ASC;

-- name: MarkStalePendingGatewayReview :exec
-- Flags payments unresolved for 24 hours for an admin. The status stays recoverable, and
-- updated_at is left alone because it dates the polling lock. A paid payment that awaits its
-- credit keeps its own code, which is what protects it.
UPDATE giki_wallet.gateway_transactions
SET gateway_message = 'Payment unresolved for 24+ hours: verify with JazzCash',
    gateway_status_code = 'STALE_REVIEW'
WHERE status IN ('PENDING', 'UNKNOWN')
  AND created_at < NOW() - INTERVAL '24 hours'
  AND (gateway_status_code IS NULL OR gateway_status_code NOT IN ('STALE_REVIEW', 'PAID_CREDIT_PENDING'));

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
      AND j.status IN ('PENDING', 'PROCESSING')
      AND j.payload::jsonb->>'txn_ref_no' = gt.txn_ref_no
  )
ORDER BY gt.created_at ASC
LIMIT 200;
