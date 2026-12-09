# Draftea — Wallet and Bet Settlement

## Approach

A **Go modular monolith** on **one Aurora PostgreSQL writer**: every money change is a single ACID
transaction over an append-only **double-entry ledger** and a guarded balance projection. Events
leave through a **transactional outbox** to one Kinesis stream, ordered per user by a sequence
taken under the balance lock. It is sized for the 12,000/s burst and can shard by user. It runs
in one region, **Mexico Central, Multi-AZ**, with snapshots copied to a second region, at an
estimated $12k/month ($10.6k with reserved instances). Components that answer no question in the
brief were cut ([architecture §7](docs/architecture.md#7-what-we-decided-not-to-build-brief-q9)).

Read: [assumptions](docs/assumptions.md), [architecture](docs/architecture.md),
[data and events](docs/data-and-events.md), [operations](docs/operations.md),
[decisions](docs/decisions/). [Specs](specs/) drive an AI agent; [`src/`](src/README.md) is the
phase 0 risk slice.

## The five decisions that matter most

1. **Ledger as source of truth, balance row as the lock**
   ([ADR 0002](docs/decisions/0002-double-entry-ledger-with-balance-projection.md)). The funds
   check and the reservation are one step on the user's balance row, so concurrent bets queue
   there and none overdraws. The house has no balance row: no global hot row, and sharding by
   user stays possible.
2. **Idempotency by constraint, not by check**
   ([ADR 0003](docs/decisions/0003-idempotency-keys-and-provider-dedup.md)). A unique index
   rejects a repeated key, so simultaneous retries cannot both pass. The key's own date picks its
   partition, so a retry after midnight still finds its bet. Deposits dedup forever.
3. **Settlement as idempotent batches, split by user**
   ([ADR 0005](docs/decisions/0005-settlement-batched-by-user-idempotent-by-version.md)). Each
   bet settles at most once per result version, so replays and resumed jobs change nothing. A
   failing bet is retried alone.
4. **Corrections by reversal, with user debt**
   ([ADR 0004](docs/decisions/0004-corrections-by-reversal-and-user-debt.md)). A correction
   reverses the old entries and settles again; nothing is updated. An uncovered clawback becomes
   debt, which blocks betting and withdrawals until repaid.
5. **Measure before adding parts**
   ([ADR 0001](docs/decisions/0001-modular-monolith-on-aurora-postgresql.md),
   [ADR 0007](docs/decisions/0007-balance-reads-replicas-or-valkey.md)). Replicas before Valkey, one
   writer before shards; each switches only on a benchmark or a bill.

## Top three risks

1. **The single writer under the worst case** (\~150k rows/s: burst plus a 500k settlement) is
   unproven. Locally, it saturates at \~4,500–5,800 bets/s (7 rows each), bound by round trips.
   A hot user is contained by a statement timeout: p99 498 → 78 ms
   ([benchmarks](src/BENCHMARKS.md)). Levers: fewer round trips, then sharding.
2. **A regional disaster means hours of outage and up to \~1 h of data to rebuild** ([G19](docs/assumptions.md)). Chosen
   over a warm standby, whose async failover can lose withdrawals already sent. Mitigation:
   withdrawals stay frozen until reconciled with the provider; quarterly restore drills.
3. **Brief conflicts resolved by assumption**: live `PENDING` within the 400 ms SLO, user debt,
   floor rounding. If rejected, [ADR 0004](docs/decisions/0004-corrections-by-reversal-and-user-debt.md) and
   [ADR 0008](docs/decisions/0008-odds-validation-and-live-acceptance.md) change, but the ledger
   does not.

## What I would do next

1. Run the phase 0 benchmark on Aurora (it ran on local PostgreSQL 16, the closest stand-in
   without AWS); then decide reads and sharding.
2. Validate the riskiest [assumptions](docs/assumptions.md) with Draftea: regional loss ([G19](docs/assumptions.md)),
   live delay ([C1](docs/assumptions.md)), user debt ([C3](docs/assumptions.md)).
3. Implement phases 2 and 3 (settlement, outbox relay), already in [specs](specs/).

AI collaboration: [notes](ai/notes.md); full transcripts: [ai/transcripts](ai/transcripts/).
