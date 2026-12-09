# Phase 3: outbox relay, Kinesis and event contracts

**Risk retired:** that downstream teams miss events, receive them out of order for a user, or
break on a schema change.

**ADR:** [0006](../docs/decisions/0006-transactional-outbox-to-kinesis.md). **Depends on:** phase 0, which already writes the outbox rows.

## Event envelope

Every event, in every version, carries this envelope:

| Field | Type | Notes |
|---|---|---|
| `event_id` | UUIDv7 | Consumers deduplicate on it (at-least-once delivery) |
| `event_type` | string enum | e.g. `BetSettled` |
| `schema_version` | int | The version of the JSON Schema in the repo |
| `occurred_at` | RFC 3339 UTC | Commit-time clock of the producing transaction |
| `partition_key` | string | `user_id` |
| `user_seq` | int64 | The user's balance version after the producing transaction; orders a user's events ([ADR 0006](../docs/decisions/0006-transactional-outbox-to-kinesis.md)). Absent on `BetRejected` |
| `correlation_id` | UUID | Links all events from one request or settlement job |
| `payload` | object | Typed per `event_type`; money as `{amount_minor, currency}` |

## Catalog (v1)

| Event | Payload essentials | Delivery |
|---|---|---|
| `BetPlaced` | bet_id, market_id, selection_id, stake, odds, mode, status | outbox, at-least-once |
| `BetAccepted` / `BetRejected` | bet_id, reason | outbox / **best-effort** for `BetRejected` |
| `BetSettled` | bet_id, market_id, outcome, result_version, payout | outbox |
| `BetResettled` | bet_id, from_version, to_version, old and new outcome, net amount | outbox |
| `BalanceChanged` | user_id, currency, available, reserved, withdrawal_hold, debt, balance_version, cause_txn_id | outbox |
| `DepositCredited` | deposit id, amount, debt_repaid | outbox |
| `WithdrawalRequested` / `Completed` / `Failed` / `Unknown` | withdrawal_id, amount, status | outbox |
| `UserDebtChanged` | user_id, currency, debt, cause | outbox |

Ordering guarantees, written in the consumer contract:
- **Ordered:** the events of one user **within one stream**.
- **Not ordered:** events of one user across streams, events across users, and the events of one
  market. Consumers join across streams by `correlation_id` or `cause_txn_id`.
- **Market-level ordering:** consumers use `result_version`.
- **Balance freshness:** consumers apply a `BalanceChanged` only if its `balance_version` is
  greater than the one they hold.

## Tasks

### P3-1 Relay

P relay workers. Each owns a hash range of `partition_key` through a lease. Each worker polls
`outbox WHERE published_at IS NULL AND hash in range ORDER BY partition_key, user_seq, event_id
LIMIT n`, publishes with `PutRecords` to the single events stream, then sets `published_at`.

Rules:
- **Never use a "last seen sequence" high-water mark.** A transaction with a lower sequence can
  commit later and would be skipped. Polling on `published_at IS NULL` cannot skip.
- Per-user order comes from `user_seq`, never from `created_at` or commit order: an application
  timestamp can be taken before the lock, and instance clocks differ. `user_seq` is the balance
  version written under the lock, so it is the order in which the balance actually changed.
- `PutRecords` partial failures are retried in order **per key**. A later record for a key is
  never published before an earlier failed one.

Acceptance:
- **AC-1** Commit outbox rows from interleaved concurrent transactions, then crash the relay
  mid-batch and restart it. Every event is published at least once, and the per-key order, checked
  by a consumer fake, is never violated.
- **AC-2** With Kinesis throttled (fake returns `ProvisionedThroughputExceeded`), placements are
  unaffected, the relay backs off, and `OutboxPublished.lagSeconds` grows and then recovers.
- **AC-3** Published partitions older than the configured retention are dropped by the maintenance
  job, never deleted row by row.

### P3-2 Schemas

JSON Schema per event type and version, under `src/internal/outbox/schemas/`. CI checks every
change for `BACKWARD` compatibility. There is no registry service ([ADR 0006](../docs/decisions/0006-transactional-outbox-to-kinesis.md)).

Acceptance:
- **AC-4** CI fails if a schema change is not backward compatible within the same version.
- **AC-5** For a breaking change, the producer emits v1 and v2 in parallel. The dual-publish window
  is configurable, with a default of 30 days; v1 retirement is a tracked task, not a code change.

### P3-3 Consumer contract document

Write `docs/data-and-events.md § Events` from this file: guarantees, dedup by `event_id`, ordering,
retention, and how to replay.

Acceptance:
- **AC-6** A reference consumer in `src/internal/outbox/consumerkit` implements dedup, ordering by
  `balance_version` and replay. Its tests send duplicates and reordered events.
