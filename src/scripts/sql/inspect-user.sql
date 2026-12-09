-- Everything one user's activity wrote, in four tables. Run with: make inspect USER_ID=<uuid>
-- Amounts are in pesos: stored as integer centavos, divided here as numeric (exact, never float).
-- UUIDv7 ids share their time prefix, so they are shortened to their last 12 characters;
-- `make psql` shows them whole.
\set QUIET on
\pset border 2
\pset linestyle unicode
\pset footer off
\pset null '-'

\echo
\echo 'USER' :user_id
\echo

\echo '1. BALANCE  (account_balances: the projection; version = user_seq of the last change)'
SELECT currency,
       (available / 100.0)::numeric(14, 2)       AS available,
       (reserved / 100.0)::numeric(14, 2)        AS reserved,
       (withdrawal_hold / 100.0)::numeric(14, 2) AS withdrawal_hold,
       (debt / 100.0)::numeric(14, 2)            AS debt,
       version,
       to_char(updated_at, 'YYYY-MM-DD HH24:MI:SS') AS updated_at
FROM account_balances WHERE user_id = :'user_id';

\echo '2. BETS  (key_day comes from the idempotency key, not from the server clock)'
SELECT '…' || right(bet_id::text, 12)              AS bet,
       '…' || right(idempotency_key::text, 12)     AS idempotency_key,
       key_day,
       status,
       (stake / 100.0)::numeric(14, 2)             AS stake,
       round(odds / 10000.0, greatest(2, scale(trim_scale(odds / 10000.0)))) AS odds,  -- 2.50, 1.875
       (payout / 100.0)::numeric(14, 2)            AS payout,
       to_char(placed_at, 'YYYY-MM-DD HH24:MI:SS') AS placed_at
FROM bets WHERE user_id = :'user_id' ORDER BY placed_at, bet_id;

\echo '3. LEDGER  (each transaction sums to zero; balance_after = the account after that entry)'
SELECT to_char(t.created_at, 'HH24:MI:SS.MS') AS at,
       t.kind,
       '…' || right(t.txn_id::text, 12)        AS txn,
       e.account,
       (e.amount / 100.0)::numeric(14, 2)      AS amount,
       (sum(e.amount) OVER (PARTITION BY e.account ORDER BY t.created_at, t.txn_id) / 100.0)::numeric(14, 2)
                                               AS balance_after
FROM ledger_entries e
JOIN ledger_transactions t USING (txn_id, created_at)
WHERE t.user_id = :'user_id'
ORDER BY t.created_at, t.txn_id, e.amount;

\echo '4. EVENTS  (outbox in relay order: user_seq, then event_id; one bet''s two events share user_seq)'
SELECT o.user_seq,
       o.event_type,
       '…' || right(o.event_id::text, 12) AS event,
       CASE WHEN o.published_at IS NULL THEN 'pending' ELSE 'published' END AS relay,
       CASE o.event_type
           WHEN 'BalanceChanged' THEN format('available %s, reserved %s',
                ((p ->> 'available_minor')::bigint / 100.0)::numeric(14, 2),
                ((p ->> 'reserved_minor')::bigint / 100.0)::numeric(14, 2))
           WHEN 'BetPlaced' THEN format('bet …%s, stake %s, payout %s',
                right(p ->> 'bet_id', 12),
                ((p ->> 'stake_minor')::bigint / 100.0)::numeric(14, 2),
                ((p ->> 'payout_minor')::bigint / 100.0)::numeric(14, 2))
           ELSE p::text
       END AS payload_summary
FROM outbox o, LATERAL (SELECT convert_from(o.payload, 'UTF8')::jsonb AS p) j
WHERE o.partition_key = :'user_id'
ORDER BY o.user_seq, o.event_id;
