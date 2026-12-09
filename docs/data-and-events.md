# Data and events

The implementable DDL is in [`specs/01-domain-and-data.md`](../specs/01-domain-and-data.md). This document explains the choices.

## 1. Stores and why

| Store | Holds | Why this store | Rejected alternative |
|---|---|---|---|
| **Aurora PostgreSQL** (Mexico Central, Multi-AZ, Standard storage) | Ledger, balances, bets, settlements, deposits, withdrawals, outbox | ACID transactions across bet + ledger + balance + outbox; CHECK and UNIQUE constraints enforce the money invariants; the team knows Postgres ([ADR 0001](decisions/0001-modular-monolith-on-aurora-postgresql.md)) | DynamoDB (100-item transaction limit, settlement batches), distributed SQL (latency, operational novelty) |
| **Aurora replicas** or **Valkey** (decided by measured read load, [ADR 0007](decisions/0007-balance-reads-replicas-or-valkey.md)) | Balance read model | 240k reads/s in the burst must not touch the writer | Reading from the writer |
| **In-process memory** | Odds and market status | Validation without a network hop inside the 400 ms budget ([ADR 0008](decisions/0008-odds-validation-and-live-acceptance.md)) | Shared cache, synchronous odds calls |
| **Kinesis Data Streams** (on-demand, one stream) | Domain events for 5+ consumers | Partitioned by user, managed, scales automatically ([ADR 0006](decisions/0006-transactional-outbox-to-kinesis.md)) | SNS+SQS FIFO (throughput per group), MSK (operations load) |
| **S3 + Object Lock** (compliance mode) | Ledger partitions older than 90 days; all events, through Firehose | 5-year immutable retention at a fraction of Aurora's price; queryable with Athena | Keeping 90 TB in Aurora (\~$9k/month at $0.105/GB) |
| **The repo** (JSON Schema per event and version) | Event schemas | Compatibility checked in CI, before consumers break; consumers read them from the repo | Glue Schema Registry: no Go client, one more service |

## 2. Money model and keys

**Accounts.** Each `(user_id, currency)` has four sub-accounts: `available`, `reserved` (stakes
of live bets), `withdrawal_hold` and `debt`. House accounts are `revenue`, `payouts` and
`provider_clearing`; they have entries only, with no balance row, so no shared row exists to
become a hot spot ([ADR 0002](decisions/0002-double-entry-ledger-with-balance-projection.md)). Amounts are `BIGINT` minor units plus `currency`. Odds are `BIGINT`
× 10⁴. The payout is floored to the minor unit ([G12](assumptions.md)).

**Ledger transactions.** All are double-entry, and each sums to zero per currency:

| Kind | Entries (s = stake, p = payout, r = debt repaid) |
|---|---|
| `bet_reserve` | available −s, reserved +s |
| `bet_lose` | reserved −s, house_revenue +s |
| `bet_win` | reserved −s, house_payouts −(p−s), user_debt +r, available +(p−r) |
| `bet_release` (void or rejected) | reserved −s, user_debt +r, available +(s−r) |
| `reversal` | the negation of a previous transaction; an uncovered debit becomes negative `user_debt` |
| `deposit` | provider_clearing −a, user_debt +r, available +(a−r) |
| `withdrawal_hold` / `_complete` / `_fail` | available ↔ withdrawal_hold ↔ provider_clearing |

**Tables and keys.** These are all the tables of the design. Those marked *(src)* exist in the
phase 0 migration ([`src/db/migrations/00001_wallet_core.sql`](../src/db/migrations/00001_wallet_core.sql)); the rest are specified in
[`specs/01-domain-and-data.md`](../specs/01-domain-and-data.md) for later phases.

| Table | Key | Partitioning | Why |
|---|---|---|---|
| `account_balances` *(src)* | `(user_id, currency)` | none (\~3M rows) | The guarded update row; `version` orders balance events |
| `ledger_transactions` *(src)* | `(txn_id, created_at)` | monthly by `created_at` | Append-only; whole partitions are archived after a snapshot |
| `ledger_entries` *(src)* | none; indexed by `(user_id, currency, account)` | monthly by `created_at` | The entries of each transaction; same archival |
| `balance_snapshots` | `(user_id, currency, as_of_month)` | none | Each sub-account's sum up to an archived month: the starting point for proofs |
| `bets` *(src)* | `(bet_id, key_day)`, plus `UNIQUE (user_id, idempotency_key, key_day)` | daily by `key_day`, taken from the UUIDv7 key | A partitioned unique index must include the partition key; deriving the partition from the key makes the key unique globally ([ADR 0003](decisions/0003-idempotency-keys-and-provider-dedup.md)) |
| `bet_settlements` | `(bet_id, key_day, result_version, kind)` | same as `bets` | Settles each bet at most once per result version ([ADR 0005](decisions/0005-settlement-batched-by-user-idempotent-by-version.md)) |
| `market_results` | `(market_id, version)` | none | Dedup and order of results |
| `settlement_jobs` | `(market_id, result_version)` | none | One job per result version; its progress is the count of `OPEN` bets left |
| `settlement_failures` | `(bet_id, key_day, result_version)` | none | Bets that failed alone after retries; each one alerts ([ADR 0005](decisions/0005-settlement-batched-by-user-idempotent-by-version.md)) |
| `deposits` | `(provider, provider_tx_id)` | none (low volume) | Permanent dedup: the provider's resend window is unknown ([G5](assumptions.md)) |
| `withdrawals` | `withdrawal_id`, plus `UNIQUE (user_id, idempotency_key)` | none | Client retries |
| `outbox` *(src)* | `(event_id, created_at)`, plus `user_seq` | hourly | `user_seq` orders a user's events; published partitions are dropped, so there is no row-delete churn |

**Archival never breaks a proof ([G10](assumptions.md)).** Before a ledger month leaves Aurora, a job writes
`balance_snapshots`: the per-user sum of each sub-account up to that month, with the archive file's
checksum. Reconciliation then checks *snapshot + live entries = projection*, and "explain this
balance" starts from the snapshot (Athena holds the detail). A `bets` partition is archived only
when none of its bets is `PENDING` or `OPEN`. Long-lived bets such as outrights keep their
partition in Aurora until they settle.

Every money table carries `user_id`, and no transaction touches two users' balance rows (except a
settlement batch, which locks in `user_id` order). Sharding by user is therefore a deployment change
([ADR 0001](decisions/0001-modular-monolith-on-aurora-postgresql.md)).

## 3. Access patterns

| Operation | Rate (peak / burst) | Path |
|---|---|---|
| Place bet | 4k/s / 12k/s | Writer: insert into `bets`, guarded `UPDATE account_balances ... RETURNING`, 2 entries, 2 outbox rows; one commit |
| Read balance | 80k/s / 240k/s | Replica or Valkey by `(user_id, currency)`; never the writer |
| Bet status and history | low | Replica: `bets` by `(user_id, placed_at)`, `bet_id` |
| Open bets of a market | per settlement | Partial index `bets(market_id) WHERE status IN ('PENDING','OPEN')` in each daily partition |
| Settle a batch | \~80 tx/s × K = 100 bets | Writer; locks in `user_id` order |
| Deposit confirmation | low | Writer; `ON CONFLICT (provider, provider_tx_id) DO NOTHING` |
| Reconciliation | continuous | Replica; per user partition |
| Explain a balance | rare (regulator) | Aurora for 90 days, then Athena over S3 |

## 4. Consistency model

- **Money decisions are strongly consistent.** Funds, debt and idempotency checks happen only in
  the writer transaction, under constraints.
- **Read-your-writes** through the response: placement and withdrawal return the new balance from
  `UPDATE ... RETURNING`.
- **Balance reads are eventually consistent.** Replicas typically lag under 100 ms. With Valkey, lag
  is p99 < 1 s outside bursts ([ADR 0007](decisions/0007-balance-reads-replicas-or-valkey.md)), and a write applies only if its `balance_version` is
  newer.
- **House totals** are computed asynchronously by reconciliation.
- **One region, Multi-AZ:** Aurora's storage commits across AZs, so an AZ failover loses no
  committed transaction ([`operations.md` §5](operations.md#5-region-loss-one-region-restorable-elsewhere)).

## 5. Events

**Delivery.** Events go through the transactional outbox to **one Kinesis stream**,
at-least-once, partition key `user_id`. Every event carries **`user_seq`**: the user's balance
version after the transaction that produced it, assigned under the balance-row lock. One user's
events are therefore totally ordered by `(user_seq, event_id)`, whatever the commit, clock or
`PutRecords` retry order. Events of different users, or of one market, are not ordered; market
events are ordered by `result_version`.
`BetRejected` is the exception: it is best-effort and published directly, because no money moves.

**Envelope** (every event, every version):

```json
{
  "event_id": "01a25a9d-2db6-7caa-b89a-1599a93ec225",
  "event_type": "BetSettled",
  "schema_version": 1,
  "occurred_at": "2026-12-08T21:03:11.123Z",
  "partition_key": "f351fc95-abca-4c1e-b4d9-7511926588b1",
  "user_seq": 42,
  "correlation_id": "4b7e2c1a-9f3d-4e8b-a6c5-2d1f0e9b8a77",
  "payload": {
    "bet_id": "01a25a9d-2db6-7fd3-9a8d-27766c7ff756",
    "market_id": "7c0e5b52-3a41-4d8f-9e2b-61f4a8d0c3e9",
    "outcome": "WON",
    "result_version": 2,
    "payout": { "amount_minor": 6250, "currency": "MXN" }
  }
}
```

`event_id` is a UUIDv7; `partition_key` is the `user_id`; the payload is typed per
`event_type`.

Money in payloads is `{"amount_minor": 25000, "currency": "MXN"}`, never a float or a bare
number.

**Catalog (v1).**

| Event | Key payload fields | Consumers (expected) |
|---|---|---|
| `BetPlaced` | bet_id, market_id, selection_id, stake, odds, mode, status | risk, analytics, regulatory |
| `BetAccepted` | bet_id, odds | notifications |
| `BetRejected` (best-effort, no `user_seq`) | user_id, reason, market_id | risk |
| `BetSettled` | bet_id, market_id, outcome, result_version, payout | notifications, bonuses, regulatory |
| `BetResettled` | bet_id, from_version, to_version, outcomes, net_amount | notifications, regulatory, risk |
| `BalanceChanged` | available, reserved, withdrawal_hold, debt, balance_version, cause_txn_id | read model, analytics |
| `DepositCredited` | deposit_id, amount, debt_repaid | notifications, bonuses |
| `Withdrawal*`: Requested, Completed, Failed, Unknown | withdrawal_id, amount | notifications, risk, regulatory |
| `UserDebtChanged` | debt, cause | risk, support |

**Guarantees consumers can rely on:**
1. Every committed money change produces its event, at least once.
2. `event_id` is stable across redeliveries, so consumers deduplicate on it.
3. Per-user order: sort by `(user_seq, event_id)`. Events of one transaction share its
   `user_seq`, and each user's `BalanceChanged` events carry 1, 2, 3… with no gap, so a consumer can
   detect a missing event and wait for it (tested in [`src/`](../src/)).
4. Replay: 24 h from Kinesis; anything older from the S3 event archive (Firehose, Object Lock),
   which also serves auditors.

**What consumers must not assume:** global or per-market order, arrival order equal to `user_seq` order, exactly-once delivery, delivery
of `BetRejected`, or latency during a record burst. Kinesis on-demand may throttle for about
15 min beyond 2× the 30-day peak (AWS documentation, verified); the outbox absorbs it, and events
arrive late, never lost.

**Schema evolution.** Each type and version is a JSON Schema in the repo, and CI rejects any change
that is not `BACKWARD` compatible. Within a version, changes are additive only (new optional fields). A breaking change
creates `vN+1`, published in parallel with `vN` for 30–60 days. `vN` is then retired, and that
retirement is a tracked task with consumer sign-off.
