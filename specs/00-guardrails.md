# Guardrails (non-negotiable)

These rules override anything else an agent infers. A change that breaks one is rejected in
review, whatever else it achieves.

## Process

- **G-1 Ask, don't assume.** On a gap, ambiguity or contradiction in the specs, stop and ask.
  Record the question in the PR.
- **G-2 Test first.** Acceptance tests are written before the code they cover, and they must fail
  first.
- **G-3 Never weaken a test** (skip, loosen an assertion, lower a concurrency count, extend a
  timeout) to make it pass. Report the failure instead.
- **G-4 No scope creep.** Implement the task, nothing more. Suggest extras in the report.
- **G-5 Migrations are append-only.** Never edit a migration that exists on the main branch; add a
  new one.

## Money

- **M-1 Never a float.** Amounts are `int64` minor units paired with a `Currency`, through the
  `money.Money` type only. No `float32` or `float64` anywhere in money, odds or payout code. A lint
  check (`forbidigo`) enforces it.
- **M-2 Odds are `int64` scaled by `money.OddsScale` (10,000).** Payout is
  `stake × odds / OddsScale` with integer division (floor to the minor unit), with overflow checked
  before multiplying.
- **M-3 Every balance change is a ledger transaction.** Balanced double-entry entries (sum = 0 per
  currency) plus the `account_balances` update, in **one** database transaction. There is no code
  path that updates `account_balances` without writing entries. Only `wallet/store` may write
  either table.
- **M-4 Ledger rows are never updated or deleted.** Corrections are new transactions with
  `reverses_txn_id` set. The database role used by the application has no `UPDATE` or `DELETE` on
  `ledger_*` tables.
- **M-5 Funds checks happen only in the writer transaction,** via the guarded update
  (`WHERE available >= $amount`). Never from a cache, replica or Valkey.
- **M-6 Currency mismatch is an error, never a conversion.**

## Concurrency and idempotency

- **C-1 Lock order.** A transaction that locks several `account_balances` rows locks them in
  ascending `(user_id, currency)` order.
- **C-2 No transaction touches two users' balance rows,** except settlement batches (C-1 applies).
  This keeps the design shardable by `user_id` ([ADR 0001](../docs/decisions/0001-modular-monolith-on-aurora-postgresql.md)).
- **C-3 Idempotency is enforced by unique constraints inside the money transaction,** never by a
  read-then-write check alone.
- **C-4 No distributed transactions, no 2PC, no dual writes.** External effects (events) go through
  the outbox in the same transaction. The one exception is `BetRejected`, which is best-effort by
  design ([ADR 0006](../docs/decisions/0006-transactional-outbox-to-kinesis.md)).
- **C-5 No `SAVEPOINT` per item in batches** (PostgreSQL subtransaction cache limit, [ADR 0005](../docs/decisions/0005-settlement-batched-by-user-idempotent-by-version.md)).

## Code

- **K-1 No magic strings or numbers.** Use typed constants and enums (`type BetStatus string` plus
  `const`). Thresholds, timeouts, sizes and limits come from configuration (`platform/config`) with
  named defaults. Exceptions: `0`/`1` in trivial arithmetic, slice indexes, and literal data in
  table-driven tests.
- **K-2 Module boundaries.** A module never reads or writes another module's tables. It calls the
  other module's exported Go API, passing the shared `pgx.Tx` when the call must be atomic.
- **K-3 Domain code is pure.** `*/domain` packages have no I/O, no clock, no randomness; time and
  IDs are injected.
- **K-4 Errors are wrapped with context** (`fmt.Errorf("reserve stake: %w", err)`), and sentinel
  errors are exported per module (`wallet.ErrInsufficientFunds`). No `panic` on business paths.
- **K-5 `context.Context` is the first parameter** of every function that does I/O, and it is
  honoured.
- **K-6 SQL is written in `db/queries/*.sql` and generated with sqlc.** No string-built SQL. No ORM.
- **K-7 No new dependency** without stating why in the PR. Allowed by default: pgx v5, sqlc,
  goose, google/uuid, the AWS SDK v2, and the New Relic Go agent (`go-agent/v3`, imported only
  by `platform/observability` and middleware).

## Data protection

- **D-1 No personal data in logs or events** beyond `user_id`. Amounts are allowed. Names, emails
  and payment details are not. **Telemetry sent to New Relic carries no `user_id` at all**: it
  leaves Mexico ([architecture §6](../docs/architecture.md#6-observability-and-alerting-proposed-not-built)). Only allow-listed custom attributes are sent.
- **D-2 Secrets come from the environment or AWS Secrets Manager,** never from code or the repo.
