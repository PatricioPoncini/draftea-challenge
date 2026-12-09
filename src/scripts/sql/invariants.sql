-- The invariants of specs/01-domain-and-data.md over the whole demo database, one row per check.
-- internal/platform/pgtest runs the same checks after every integration test.
\set QUIET on
\pset border 2
\pset linestyle unicode
\pset footer off
\pset null '-'

\echo
\echo 'INVARIANTS  (violations = rows that break the check; first = one of them, to start digging)'
WITH
i1 AS (
    SELECT txn_id::text AS offender
    FROM ledger_entries GROUP BY txn_id, currency HAVING sum(amount) <> 0
),
i2 AS (
    SELECT b.user_id::text AS offender
    FROM account_balances b
    LEFT JOIN (
        SELECT user_id, currency,
               coalesce(sum(amount) FILTER (WHERE account = 'user_available'), 0)       AS available,
               coalesce(sum(amount) FILTER (WHERE account = 'user_reserved'), 0)        AS reserved,
               coalesce(sum(amount) FILTER (WHERE account = 'user_withdrawal_hold'), 0) AS withdrawal_hold,
               -coalesce(sum(amount) FILTER (WHERE account = 'user_debt'), 0)           AS debt
        FROM ledger_entries GROUP BY user_id, currency
    ) l USING (user_id, currency)
    WHERE (b.available, b.reserved, b.withdrawal_hold, b.debt)
          IS DISTINCT FROM (l.available, l.reserved, l.withdrawal_hold, l.debt)
),
i4 AS (
    SELECT b.user_id::text AS offender
    FROM account_balances b
    LEFT JOIN (
        SELECT user_id, currency, sum(stake) AS stakes FROM bets
        WHERE status IN ('PENDING', 'OPEN') GROUP BY user_id, currency
    ) s USING (user_id, currency)
    WHERE b.reserved <> coalesce(s.stakes, 0)
),
seq AS (
    SELECT b.user_id::text AS offender
    FROM account_balances b
    LEFT JOIN (
        SELECT partition_key::uuid AS user_id, count(*) AS events,
               count(DISTINCT user_seq) AS distinct_seqs, max(user_seq) AS max_seq
        FROM outbox WHERE event_type = 'BalanceChanged' GROUP BY partition_key
    ) e USING (user_id)
    WHERE (e.events, e.distinct_seqs, e.max_seq) IS DISTINCT FROM (b.version, b.version, b.version)
),
checks (ord, name, violations, first) AS (
    SELECT 1, 'I-1  every ledger transaction sums to zero', count(*), min(offender) FROM i1
    UNION ALL
    SELECT 2, 'I-2  each balance equals the sum of its ledger entries', count(*), min(offender) FROM i2
    UNION ALL
    SELECT 3, 'I-4  reserved equals the stakes of open bets', count(*), min(offender) FROM i4
    UNION ALL
    SELECT 4, 'SEQ  BalanceChanged user_seq is 1..version, no gap or repeat', count(*), min(offender) FROM seq
)
SELECT name AS "check",
       violations,
       CASE WHEN violations = 0 THEN 'PASS' ELSE 'FAIL' END AS result,
       first
FROM checks ORDER BY ord;

\echo 'ROWS IN THE DEMO DATABASE'
SELECT (SELECT count(*) FROM account_balances) AS users,
       (SELECT count(*) FROM bets)             AS bets,
       (SELECT count(*) FROM ledger_entries)   AS ledger_entries,
       (SELECT count(*) FROM outbox)           AS events;
