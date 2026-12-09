# Phase 2: settlement, duplicates, ordering and corrections

**Risk retired:** that a 500,000-bet market misses 95% within 60 s and 100% within 5 min; that a
duplicate, out-of-order or corrected result pays twice; or that a crash mid-market loses or repeats
money.

**ADRs:** [0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md), [0005](../docs/decisions/0005-settlement-batched-by-user-idempotent-by-version.md). **Depends on:** phase 0.

## Tasks

### P2-0 Migration

A goose migration adds `market_results`, `settlement_jobs`, `settlement_failures` and
`bet_settlements` (daily by `key_day`, primary key `(bet_id, key_day, result_version, kind)`), and
extends `ensure_partitions` to it. The app role gets `SELECT, INSERT` only on `bet_settlements`.

### P2-1 Result intake

The results consumer stores `market_results(market_id, version)` and creates a
`settlement_jobs(market_id, version)` row in the same transaction. Rules ([G1](../docs/assumptions.md)):

| Incoming version vs latest stored | Action |
|---|---|
| Equal | Duplicate: ack, no-op |
| Lower | Stale: ack, no-op, increment the `stale_results_total` metric |
| Higher, market not settled yet | Settle with this version |
| Higher, market already settled | Correction: job of kind `resettle` |

Acceptance:
- **AC-1** Results delivered as v1, v1, v3, v2 produce exactly one settlement under v1 and one
  correction to v3. v2 is ignored as stale.

### P2-2 Fan-out and batches

A job first resolves the market's `PENDING` bets. Normally the phase 1 worker has decided them; a
market with a result is suspended, so they end `REJECTED`. The job never waits on that worker
alone: any `PENDING` bet past its `decide_by` (placed time + delay + grace, set at placement) is
rejected by the job itself, with the same guarded `WHERE status = 'PENDING'` update and a
`bet_release`. A dead acceptance worker therefore delays a settlement by at most the grace. The job then splits the market's
`OPEN` bets into P partitions by `hash(user_id)`. Each
partition worker holds a lease (`settlement_jobs` partition row with `lease_until`) and processes
batches of up to K bets, ordered by `(user_id, bet_id)`. P, K and the lease duration come from
config.

Per batch:
1. **Pure pre-validation in `settlement/domain`.** It computes each bet's ledger transaction from
   the outcome, the stake and the odds. Bets that fail validation leave the batch and go to the
   failure path.
2. **One transaction for the rest:**
   - lock balance rows in `user_id` order (guardrail C-1);
   - insert `bet_settlements` (the PK guards I-5);
   - insert the ledger transactions and entries, and update the balances;
   - `UPDATE bets SET status = $outcome, result_version = $v WHERE status = 'OPEN' ...`;
   - insert the outbox rows: `BetSettled` and `BalanceChanged`.

Acceptance:
- **AC-2** A market with 500,000 bets over 200,000 users, on the docker compose PostgreSQL, settles completely.
  The test reports the throughput and the time to 95% and to 100%. Interpret it against the SLO and
  state what Aurora would change.
- **AC-3** After settlement, I-1 through I-5 hold, and Σ(house_revenue − house_payouts) equals the
  expected market P&L computed independently in the test.

### P2-3 Partial failure ([ADR 0005](../docs/decisions/0005-settlement-batched-by-user-idempotent-by-version.md))

If the batch transaction fails, the same batch is re-run **one transaction per bet**. Healthy bets
commit. A failing bet is retried asynchronously up to the configured maximum (default 3), with the
configured backoff (default 30 s), and then goes to `settlement_failures` and an alert fires.

Acceptance:
- **AC-4** A batch of 100 with one poisoned bet (injected through a store fake that fails on that
  `bet_id`): 99 settle within the batch's time plus one fallback pass, and the poisoned bet ends in
  `settlement_failures` after 3 attempts, with funds still `reserved`.
- **AC-5** No `SAVEPOINT` appears in the settlement SQL (guardrail C-5). A grep test enforces it.

### P2-4 Crash and resume

Acceptance:
- **AC-6** Kill a worker, through context cancellation at a random batch, at several points.
  After restart, every bet is settled exactly once (I-5): no duplicate `bet_settlements` rows, and
  the ledger is unchanged compared with an uninterrupted run.
- **AC-7** Two workers that both believe they own a partition (an expired lease race) produce no
  double settlement. The PK rejects the second writer, and that rejection is treated as "already
  done", not as an error.

### P2-5 Corrections ([ADR 0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md))

A `resettle` job processes the bets settled under the old version. Per bet:
1. reversal transactions that negate the old version's entries (`reverses_txn_id` set);
2. settlement under the new version;
3. both in one transaction.

If `available` cannot cover a reversal's debit, the shortfall is booked to `user_debt`
([`01-domain-and-data.md`](01-domain-and-data.md), sign convention).

Acceptance:
- **AC-8** Won → lost correction on a user who withdrew everything: available = 0, debt = the
  payout minus the stake recovered, and I-1 and I-2 hold. A `UserDebtChanged` event is emitted.
- **AC-9** Applying the same correction twice changes nothing the second time.
- **AC-9b** A user with debt 150 whose other open bet wins 300 ends with debt 0 and available
  +150. A `UserDebtChanged` event is emitted, and I-1 and I-2 hold.
- **AC-10** Correction chain v1 (won) → v2 (void) → v3 (won): the final balances equal a direct
  settlement under v3.

### P2-6 Operator command

`worker resettle --market <id> --version <v>` replays the failures for that market idempotently.

Acceptance:
- **AC-11** Running it twice is a no-op the second time. It is documented in the runbook section of
  [`docs/operations.md`](../docs/operations.md).
