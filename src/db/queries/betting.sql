-- name: InsertBet :one
-- ON CONFLICT DO NOTHING makes a concurrent retry with the same key block on the unique index
-- until the first transaction ends: if it committed, this returns no row and the caller replays
-- the stored bet; if it rolled back, this insert proceeds as a new placement.
INSERT INTO bets (bet_id, user_id, idempotency_key, key_day, request_hash, market_id, selection_id,
                  mode, currency, stake, odds, payout, status, placed_at, updated_at)
VALUES (@bet_id, @user_id, @idempotency_key, @key_day, @request_hash, @market_id, @selection_id,
        @mode, @currency, @stake, @odds, @payout, @status, @placed_at, @placed_at)
ON CONFLICT (user_id, idempotency_key, key_day) DO NOTHING
RETURNING bet_id;

-- name: GetBetByIdempotencyKey :one
SELECT bet_id, user_id, idempotency_key, key_day, request_hash, market_id, selection_id, mode,
       currency, stake, odds, payout, status, placed_at
FROM bets
WHERE user_id = @user_id AND idempotency_key = @idempotency_key AND key_day = @key_day;
