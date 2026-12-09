-- name: ReserveFunds :one
-- The guarded update is the concurrency control for money: two concurrent bets of one user
-- serialize on this row, and the second sees the reduced balance. Zero rows means the funds
-- or the debt check failed, and nothing else in the transaction may be written.
UPDATE account_balances
SET available  = available - @amount::bigint,
    reserved   = reserved + @amount::bigint,
    version    = version + 1,
    updated_at = @now
WHERE user_id = @user_id
  AND currency = @currency
  AND available >= @amount::bigint
  AND debt = 0
RETURNING user_id, currency, available, reserved, withdrawal_hold, debt, version;

-- name: GetBalance :one
SELECT user_id, currency, available, reserved, withdrawal_hold, debt, version
FROM account_balances
WHERE user_id = @user_id AND currency = @currency;

-- name: OpenAccount :exec
INSERT INTO account_balances (user_id, currency, updated_at)
VALUES (@user_id, @currency, @now)
ON CONFLICT (user_id, currency) DO NOTHING;

-- name: CreditAvailable :one
UPDATE account_balances
SET available  = available + @amount::bigint,
    version    = version + 1,
    updated_at = @now
WHERE user_id = @user_id AND currency = @currency
RETURNING user_id, currency, available, reserved, withdrawal_hold, debt, version;

-- name: InsertLedgerTransaction :exec
WITH txn AS (
    INSERT INTO ledger_transactions (txn_id, kind, user_id, currency, reference_type, reference_id, created_at)
    VALUES (@txn_id, @kind, @user_id, @currency, @reference_type, @reference_id, @created_at)
)
INSERT INTO ledger_entries (txn_id, account, user_id, currency, amount, created_at)
SELECT @txn_id, unnest(@accounts::text[]), @user_id, @currency, unnest(@amounts::bigint[]), @created_at;
