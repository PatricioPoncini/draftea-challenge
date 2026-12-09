# 0007. Balance reads: Aurora replicas if two suffice, otherwise a Valkey read model

## Context

Users read their balance about 20 times per bet placed ([G4](../assumptions.md): balance only). That is about 8,000
reads/s on average, 80,000/s at sustained peak and **240,000/s** in the post-goal burst. These
reads must not touch the writer.

## Options considered

1. **Aurora read replicas.** No extra pipeline, and lag is typically tens of ms. But PK-read
   throughput per replica is unmeasured. Our estimate was 30–50k/s on a `db.r6g.2xlarge`, which is
   low confidence. That suggests about 6–8 replicas for the burst, at $797/month each (verified
   on-demand price, Mexico Central): about $4.8–6.4k/month. Aurora's maximum is 15 replicas.
2. **ElastiCache (Valkey) read model**, populated by an outbox consumer. 3 shards × 2 nodes
   `cache.r7g.large`: $806/month (verified, Mexico Central). The dataset is about 3M accounts × \~200 B ≈ 600 MB, so
   it fits entirely in memory and nothing is evicted.
3. **Full CQRS** with separate domain models for reads. It is not needed: reads are a projection
   of one table.

## Decision

**Gated by a benchmark: simpler wins.** If the replica benchmark ([`specs/`](../../specs/), phase 0) shows that
**one or two** Aurora replicas serve 240,000 PK reads/s within the read SLO, use option 1 and do
not build Valkey or the projector. Replica lag (typically under 100 ms, shared storage) is smaller
than projector lag, but it is not zero, so read-your-writes still relies on the placement response.
**Expected outcome:** at our own 30–50k/s per replica, two replicas fall short of 240k/s, so
Valkey is likely. Before building it, ask whether the 20 reads per bet are
client polling ([G4](../assumptions.md)): a balance ETag on `balance_version` could cut most of them.

Otherwise, use option 2, described as a **read model**, not CQRS:

- **Write path:** a Kinesis consumer applies `BalanceChanged` events to Valkey. Each event carries
  the full balance after the change plus a per-account `balance_version`. The consumer writes only
  if the new version is greater, so duplicates and reordering are harmless.
- **Read-your-writes:** placement and withdrawal responses return the new balance, taken from the
  writer's `UPDATE ... RETURNING`. Valkey only has to catch up before the next refresh. SLO: event
  lag p99 < 1 s outside bursts.
- **Fallback:** on a Valkey miss or outage, read from an Aurora replica, **never the writer**, with
  a concurrency limit and load shedding.
- **Never used for money decisions:** funds checks happen only in the writer transaction.
- **Rebuild:** a cold start or corruption is fixed by bulk-loading `account_balances` from a
  replica, then resuming the stream.

## What we give up

- A projector to run, and a second store to monitor.
- Balances shown can lag by seconds during a burst ([ADR 0006](0006-transactional-outbox-to-kinesis.md)).
- One more cluster in the cost and on-call surface.

## What would make us change our mind

- Valkey was chosen and its lag during bursts becomes user-visible in complaints. Then serve the
  balance from a replica for N seconds after a user's own write.
- Replicas were chosen and read volume later needs more than two of them. Revisit Valkey with the
  cost table above.
