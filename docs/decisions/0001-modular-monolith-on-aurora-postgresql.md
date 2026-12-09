# 0001. Modular monolith in Go on a single Aurora PostgreSQL writer, ready to shard by user

## Context

Placing a bet must atomically: check funds, create the bet, write ledger entries, update the
balance projection, and record an outbound event. Settlement must atomically move money for many
bets. Load: 4,000 placements/s sustained, 12,000/s for about 60 s after a goal, p99 < 400 ms,
99.95% availability. Six engineers build and run it, on-call included.

## Options considered

1. **Microservices (wallet, bets, settlement) with sagas.** Independent deploys, but every
   placement becomes a distributed workflow with compensations. That is more failure modes and more
   on-call load, with no throughput gain: every path still ends in the same money rows.
2. **Modular monolith, one PostgreSQL database.** Money changes are plain ACID transactions.
   Modules (`wallet`, `betting`, `settlement`, `outbox`) have explicit Go interfaces and own their
   tables. The cost is one deployable and one writer.
3. **Distributed SQL (CockroachDB, Aurora DSQL) or DynamoDB transactions.** Scales writes
   horizontally. It costs higher per-transaction latency, unfamiliar failure modes and, for
   DynamoDB, a 100-item transaction limit that complicates settlement batches.

## Decision

Option 2: a Go modular monolith on **Aurora PostgreSQL**, one writer plus replicas, deployed on ECS
Fargate. The writer's real ceiling is unknown until measured. The [`src/`](../../src/) benchmark measures
placement transactions per second against the burst.

The design is **shard-ready by `user_id`** from day 1:
- every money table carries `user_id`;
- no transaction touches two users' rows;
- the house has no balance row ([ADR 0002](0002-double-entry-ledger-with-balance-projection.md)).

If one writer is not enough, the move is N clusters routed by `user_id` hash: a deployment change,
not a redesign.

## What we give up

- Independent scaling and deployment per module. Settlement and placement share the writer and
  compete during busy evenings.
- A single writer is a single point of failure for placement. Aurora failover (tens of seconds)
  consumes part of the 99.95% budget (about 21.9 min/month).
- Cross-user queries (for example "all bets on a market") become scatter-gather after sharding.

## What would make us change our mind

- The benchmark shows one writer cannot sustain 12,000 placements/s within p99 400 ms, even on a
  larger instance. The local run found round trips, not CPU, to be the limit, so the first lever
  is fewer round trips per placement. Only then do we shard by user, or evaluate Aurora Limitless.
- Settlement measurably degrades placement latency. We would move settlement to its own cluster
  partition or schedule it.
- The team grows past about 15 engineers with conflicting release cadences. Split modules into
  services along the existing boundaries.
