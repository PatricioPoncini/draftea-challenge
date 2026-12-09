# Phase 0: risk slice (wallet core, placement transaction, benchmarks)

**Risk retired:**
- Whether one Aurora PostgreSQL writer can run the placement transaction at 4,000/s sustained and
  12,000/s in a burst, within p99 < 400 ms.
- Whether the balance invariant survives concurrent bets, retries and duplicates.
- Whether a replica can serve balance reads at 240,000/s. That number decides [ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md).

**ADRs:** [0001](../docs/decisions/0001-modular-monolith-on-aurora-postgresql.md), [0002](../docs/decisions/0002-double-entry-ledger-with-balance-projection.md), [0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md), [0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md).

**Out of scope:** HTTP, odds validation (odds arrive as a trusted parameter), live `PENDING`,
settlement, the outbox relay, and deposits through the provider (tests seed balances through
`wallet.SeedForTest`, which writes a balanced `deposit` transaction with no debt repayment).

## Tasks

### P0-1 Money and odds (`internal/money`)

`Money`, `Currency`, `Odds`, `Payout`, plus `Add` and `Sub` with currency checks, as specified in
[`01-domain-and-data.md`](01-domain-and-data.md).

Acceptance:
- **AC-1** `Payout` floors: stake 3333 at odds 21500 gives 7165.
- **AC-2** `Payout` returns `ErrOverflow` when `stake × odds` exceeds `int64`, and never wraps.
- **AC-3** Operations across currencies return `ErrCurrencyMismatch`.
- **AC-4** The code contains no float types. `forbidigo` is configured in `.golangci.yml` and passes.

### P0-2 Schema and migrations

Goose migrations for `account_balances`, `ledger_transactions`, `ledger_entries`, `bets`
(partitioned daily by `key_day`) and `outbox`. Nothing else: tables for later phases arrive with them. Create a partition-maintenance
function that keeps partitions created N days ahead, with N from config.

Acceptance:
- **AC-5** Migrations apply and roll back cleanly on PostgreSQL 16 ([`src/docker-compose.yml`](../src/docker-compose.yml); each test creates and drops its own database).
- **AC-6** Inserting two bets with the same `(user_id, idempotency_key)` fails on the unique
  constraint even when the second insert happens "after midnight". The test sets the clock across a
  partition boundary, which proves the key-derived partitioning of [ADR 0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md).
- **AC-7** The application role cannot `UPDATE` or `DELETE` `ledger_*` rows (guardrail M-4).

### P0-3 Wallet reserve (`internal/wallet`)

`domain.BuildReserve(stake) → []Entry` (pure) and
`app.Reserve(ctx, tx, userID, stake, ref) (Balance, error)`.

`Reserve` runs, in the caller's transaction:
1. the guarded `UPDATE account_balances SET available = available - $s, reserved = reserved + $s,
   version = version + 1 WHERE user_id = $u AND currency = $c AND available >= $s AND debt = 0
   RETURNING *`;
2. if zero rows come back, it reads the row to tell the two causes apart and returns
   `wallet.ErrDebtOutstanding` (debt > 0) or `wallet.ErrInsufficientFunds`;
3. otherwise it inserts the ledger transaction and its entries.

Acceptance:
- **AC-8** The entries built by the domain sum to zero (table-driven, including edge amounts).
- **AC-9** Insufficient funds leaves no ledger rows and no balance change.
- **AC-9b** With `debt > 0`, `Reserve` returns `ErrDebtOutstanding` and writes nothing, even when
  `available >= stake` ([ADR 0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md)).

### P0-4 Place bet (`internal/betting`)

`app.PlaceBet(ctx, cmd)`. The command carries user, IK (UUIDv7), market, selection, stake and odds.
One transaction, opened with `BEGIN; SET LOCAL statement_timeout = <config>` in a single round
trip:
1. validate the IK (version 7, embedded time within the configured window);
2. compute `request_hash`;
3. `INSERT INTO bets ... ON CONFLICT (user_id, idempotency_key, key_day) DO NOTHING RETURNING`;
4. if nothing was inserted, load the existing bet: if its hash matches, return the stored result;
   otherwise return `ErrIdempotencyConflict`;
5. `wallet.Reserve`;
6. insert the `BetPlaced` and `BalanceChanged` outbox rows, both with `user_seq` = the balance
   version returned by step 5;
7. commit, and return the bet plus the new balance (read-your-writes, [ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md)).

Acceptance:
- **AC-10** A happy path writes 1 bet, 1 ledger transaction, 2 entries, 1 balance update and 2
  outbox rows, all in one commit.
- **AC-11** On insufficient funds, nothing is written (no bet, no IK), and a retry with the same IK
  after a deposit succeeds ([ADR 0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md)).
- **AC-12** Same IK with a different payload returns `ErrIdempotencyConflict`.
- **AC-13** An IK that is not v7, or whose time is outside the window, is rejected before any write.
- **AC-13b** While another transaction holds the user's balance row, `PlaceBet` returns `ErrBusy`
  within the statement timeout, writes nothing, and succeeds on retry once the row is free.

### P0-5 Concurrency and idempotency tests (integration, `-race`)

These tests try to break the invariants.

- **AC-14 Double spend.** Balance 1,000 and 50 goroutines each betting 100 on the same user, at
  the same time. Exactly 10 succeed and 40 get `ErrInsufficientFunds`. Final available = 0,
  reserved = 1,000, and I-1, I-2 and I-4 hold.
- **AC-15 Retry storm.** 20 goroutines send the same IK and payload. Exactly 1 bet exists, all 20
  receive the same `bet_id`, and the money moved once.
- **AC-16 Mixed load.** 200 users × random concurrent bets for 10 s. At the end, a reconciliation
  query proves I-1, I-2 and I-4 for every user, and each user's `BalanceChanged` events carry
  `user_seq` 1..version with no gap or duplicate.
- **AC-17** No test uses sleeps for synchronisation. Use barriers (`sync.WaitGroup` or channels).

### P0-6 Benchmarks (the reason this phase exists)

`BenchmarkPlaceBet` uses `b.RunParallel` against a real PostgreSQL, located by the
`BENCH_DATABASE_URL` environment variable. It defaults to the docker compose database and can be pointed at
Aurora without code changes.

Scenarios, named constants in the benchmark file:
- **(a) uniform:** 100,000 users;
- **(b) hot user:** 10% of traffic on one user, the bot or high-roller case;
- **(c) burst:** parallelism ramped to the level that saturates the database.

Report, via `b.ReportMetric`: placements/s, p50, p95 and p99 latency in ms (from an HDR-style
histogram, not averages), and rows written per placement.

`BenchmarkReplicaBalanceRead` measures PK reads/s of `account_balances` on a read-only connection.

Acceptance:
- **AC-18** Results are recorded in [`src/BENCHMARKS.md`](../src/BENCHMARKS.md) with: hardware, PostgreSQL version and
  settings, and the scenario parameters.
- **AC-19 Interpretation, mandatory.** For each scenario, state:
  - the measured throughput against 4,000/s and 12,000/s, and the p99 against 400 ms;
  - what the bottleneck was: CPU, WAL fsync, lock wait on a hot row, or connection pool;
  - what the local number does **not** prove about Aurora, whose storage, commit path and
    instance size differ.
- **AC-20** The hot-user scenario reports how many placements/s one user can sustain. This is the
  hot-row ceiling, and the input for the placement statement timeout.
- **AC-21** [`BENCHMARKS.md`](../src/BENCHMARKS.md) includes the **Aurora run plan**: instance (`db.r6g.4xlarge` writer,
  plus one `db.r6g.2xlarge` replica for the read benchmark), duration, estimated cost ($3.28/h
  on-demand for writer and replica, verified prices), and the go/no-go thresholds:
  - writer: ≥ 12,000 placements/s at p99 < 400 ms, or sharding ([ADR 0001](../docs/decisions/0001-modular-monolith-on-aurora-postgresql.md)) is scheduled;
  - replicas: if 1–2 serve 240,000 reads/s, Valkey is not built ([ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md)).
