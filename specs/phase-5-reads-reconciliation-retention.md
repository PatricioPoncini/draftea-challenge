# Phase 5: balance reads, reconciliation, retention and observability

**Risk retired:** that balance reads overload the writer, that ledger drift goes unnoticed, and
that 5-year storage cost grows without bound.

**ADRs:** [0002](../docs/decisions/0002-double-entry-ledger-with-balance-projection.md), [0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md). **Depends on:** phases 0–4.

## Tasks

### P5-1 Read path, gated by the phase 0 benchmark ([ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md))

The task branch is decided by the result of phase 0 AC-21. **Do not implement both branches.**

- **Branch A, replicas** (1–2 replicas serve 240,000 reads/s):
  - `GET /v1/balances/{currency}` reads `account_balances` from a replica pool, with a concurrency
    limit;
  - when the limit is reached, it sheds load with `503` and `Retry-After`;
  - it never falls back to the writer.
- **Branch B, Valkey:**
  - a Kinesis consumer applies `BalanceChanged` with
    `SET IF balance_version > stored` (a Lua script);
  - a miss or outage falls back to a replica pool, never the writer;
  - a `rebuild` command bulk-loads from a replica and then resumes from the stream.

Acceptance:
- **AC-1** A load test at 240,000 reads/s against the chosen branch meets the read SLO, with zero
  queries on the writer, verified through `pg_stat_statements` on the writer.
- **AC-2** (Branch B only) Duplicate and reordered `BalanceChanged` events never move a cached
  balance backwards.

### P5-2 Reconciliation job

The job runs every configured interval, per partition of users, against a replica. It checks:
- **I-1:** every ledger transaction sums to zero;
- **I-2:** each projection equals its latest `balance_snapshots` row plus the sum of its entries
  still in Aurora (all entries if no month has been archived);
- **I-4:** reserved equals the stakes of open bets.

The house totals are computed here, asynchronously, because the house has no balance row.

Acceptance:
- **AC-3** A test that corrupts a projection row directly in SQL is detected in the next run, and
  the alert names the user and the delta.
- **AC-4** The job reports its runtime and its row throughput. It must finish within its interval
  at 1 billion bets/month, or be redesigned to work incrementally by partition.

### P5-3 Retention and archival ([G10](../docs/assumptions.md))

- A monthly job exports `ledger_*`, `bets` and `bet_settlements` partitions older than 90 days to
  S3 as Parquet, under Object Lock in compliance mode, retained 5 years.
- **Before a ledger month leaves Aurora**, it writes `balance_snapshots` for that month: each
  user's sub-account sums up to the month's end, plus the archive checksum, in one transaction.
- **A `bets` partition is archived only if none of its bets is `PENDING` or `OPEN`.** Long-lived
  bets (outrights, [G18](../docs/assumptions.md)) keep their partition, and its `bet_settlements` twin, in Aurora.
- It verifies the export: row counts and a per-partition checksum.
- Only after that verification does it detach and drop the partition.

Acceptance:
- **AC-5** A partition whose export fails verification is never dropped.
- **AC-5b** After archiving a month, reconciliation still reports zero drift (snapshot + live
  entries), and a `bets` partition holding one `OPEN` bet is not archived.
- **AC-6** An "explain this balance" query that rebuilds any user's balance history from Aurora
  plus the S3 archive (Athena) is documented and tested on a sample.

### P5-4 Observability and SLO metrics

These signals, reported to New Relic through the Go agent ([`docs/architecture.md` §6](../docs/architecture.md#6-observability-and-alerting-proposed-not-built)), are the SLO
sources named in [`docs/operations.md`](../docs/operations.md). None carries `user_id` (guardrail D-1):
- `Transaction` for `POST /v1/bets`, with attributes `mode` and `outcome`; business 4xx are
  marked as expected errors;
- `Transaction` for `GET /v1/balance`;
- custom event `BetSettled` with `lagSeconds`, from result receipt to settle commit ([G11](../docs/assumptions.md));
- custom event `OutboxPublished` with `lagSeconds`;
- custom event `ReconciliationRun` with `driftCount`, also published as a CloudWatch metric
  (the backstop alarm);
- custom event `WithdrawalsUnknown` with `count` and `oldestAgeSeconds`.

Acceptance:
- **AC-7** Each SLO in [`docs/operations.md`](../docs/operations.md) maps to exactly one metric and query, listed in a
  table.
