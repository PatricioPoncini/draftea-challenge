# 0002. Double-entry ledger as source of truth, with a balance projection in the same transaction

## Context

Every balance change must be explainable to a regulator: what, why and in what order, kept
immutable for 5 years. Two concurrent bets that together exceed the balance must not both pass.
The stake must leave the *available* balance when a bet is accepted.

## Options considered

1. **Mutable balance column only** (`UPDATE balance = balance - x`). Fast, but has no history: it
   cannot prove or rebuild a balance.
2. **Append-only entries, balance = `SUM(entries)` per request.** Fully auditable. But concurrent
   bets need a lock or `SERIALIZABLE` retries anyway, and each read costs O(history): a 5-year user
   would be summed 4,000 times per second.
3. **Append-only double-entry ledger plus a balance projection row**, updated in the same
   transaction with a guarded update (`... WHERE available >= stake`) and `CHECK (available >= 0)`.
4. **Event sourcing** with snapshots. Same audit benefit as 3, plus replay tooling and snapshot
   management the team does not need.

## Decision

Option 3.
- **Entries:** `ledger_entries` is append-only and double-entry: every transaction's entries sum
  to zero per currency.
- **Sub-accounts:** each `(user_id, currency)` has `available`, `reserved` and `debt`. Reserving a
  stake is an entry `available → reserved`, not a separate mechanism.
- **Projection:** `account_balances` holds one row per `(user_id, currency)`, updated in the same
  transaction as the entries. The guarded `UPDATE` is what serializes two concurrent bets: the
  second sees the reduced balance and fails with "insufficient funds".
- **House accounts** (`house:revenue`, `house:payouts`, `house:provider_clearing`) have entries
  only, no balance row. A shared row would serialize every bet at roughly 1/(lock hold time).
  House totals are computed asynchronously.

Lifecycle (stake 100, odds 2.50):

| Event | Entries |
|---|---|
| Place | available −100, reserved +100 |
| Lose | reserved −100, house:revenue +100 |
| Win | reserved −100, house:payouts −150, available +250 |
| Void | reserved −100, available +100 |

**Proof:** a reconciliation job re-sums the ledger per account and compares it with the
projection. Any difference pages on-call. Once months are archived to S3, the sum starts from a
`balance_snapshots` row written before archiving ([`data-and-events.md` §2](../data-and-events.md#2-money-model-and-keys)), so the proof never
depends on data that left Aurora.

## What we give up

- Two writes per money change (entries plus projection) and a reconciliation job to run.
- House balances are not real-time.
- Writes to `ledger_entries` grow by about 1.5 TB/month ([G7](../assumptions.md)). Partitioning, archiving and
  per-month balance snapshots become mandatory.

## What would make us change our mind

- Reconciliation finds drift between the projection and the ledger in production. That would mean
  a bypass path exists: remove it, don't loosen the check.
- The business needs a real-time house exposure figure. Add sharded house sub-accounts, not one row.
