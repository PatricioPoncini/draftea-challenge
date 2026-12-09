# 0005. Settlement: user-partitioned atomic batches, idempotent by result version

## Context

A market with up to 500,000 open bets resolves. 95% must settle within 60 s and all within 5 min.
Results arrive at least once, possibly out of order, and are sometimes corrected ([G1](../assumptions.md)). The process
can die halfway. Every bet moves money, losers included (`reserved → house:revenue`).

95% × 500,000 in 60 s ≈ **7,900 bets/s** on the same writer that handles live placement.

## Options considered

1. **One transaction per bet, fully parallel.** About 7,900 commits/s; two workers settling one
   user contend on its balance row and can deadlock.
2. **Atomic batches partitioned by `user_id`.** Each worker owns a hash range of users and settles
   up to K bets per transaction, locking balance rows in `user_id` order. With K = 100 that is
   about 80 commits/s.
3. **Settle winners and voids first, losers lazily.** Fewer writes, but losers' funds stay
   reserved and the "every bet resolves" invariant is lost.

## Decision

Option 2. The flow:

1. **Result intake.** `market_results(market_id, version)` is unique. Same version: ack and drop.
   Lower version: stale, ack and drop. Higher version on an already settled market: correction
   ([ADR 0004](0004-corrections-by-reversal-and-user-debt.md)).
2. **Fan-out.** A settlement job for `(market_id, version)` splits open bets into P partitions by
   `hash(user_id)`. P and K are configuration, chosen by benchmark.
3. **Batch.** Domain checks run in Go first (pure function: bet state, result version, payout);
   bets that fail them leave the batch for the failure path. The rest are one transaction: lock
   balance rows in `user_id` order; write entries; flip `bets.status` with
   `WHERE status = 'OPEN'`; insert outbox rows. One commit per batch on the happy path.
4. **Idempotency and checkpointing.** `bet_settlements` has the primary key
   `(bet_id, key_day, result_version, kind)`. The checkpoint *is* bet state: after a crash the job
   re-selects bets still `OPEN`; settled bets are no-ops.
5. **Partial failure: one bad bet never delays the others.**
   - If the batch transaction fails, the batch is re-run **one transaction per bet**. Healthy
     bets commit immediately.
   - Only the failing bet enters the retry policy: up to 3 retries, 30 s apart, run
     asynchronously so the partition worker keeps going.
   - A bet that still fails goes alone to `settlement_failures`, pages on-call, and is replayed
     by an idempotent `resettle` command. Its funds stay `reserved`, never lost.
   - Rejected: a `SAVEPOINT` per bet. PostgreSQL caches only 64 subtransactions per transaction
     (`PGPROC_MAX_CACHED_SUBXIDS`); K = 100 would hit a known performance cliff.

## What we give up

- A failed batch costs one wasted transaction plus K single-bet commits: slower, but only on the
  failure path.
- Partition ownership needs a lease per hash range.
- Settlement shares the writer with placement; a concurrency limit protects placement p99.

## What would make us change our mind

- The benchmark shows settlement batches push placement p99 over 400 ms. Lower P, cap settlement
  throughput, or shard by user ([ADR 0001](0001-modular-monolith-on-aurora-postgresql.md)).
- The provider cannot supply a version ([G1](../assumptions.md)). Order by provider timestamp, with a tie-break rule
  agreed with them.
