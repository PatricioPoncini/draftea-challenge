# 0006. Events: transactional outbox to one Kinesis stream, ordered per user by `user_seq`

## Context

Notifications, bonuses, risk, analytics and regulatory reporting react to bet and money changes,
and need reliable delivery, a clear ordering rule and evolvable schemas.

Volume: 2 events per placement and 2 per settlement, at about 1 KB each. That is \~1.6 MB/s on
average, \~8 MB/s at sustained peak, \~24 MB/s in the post-goal burst, and \~40 MB/s if a large
market settles at the same time.

## Options considered

1. **Publish to the broker after commit** (dual write). A crash between commit and publish loses
   the event, so downstream drifts from the ledger.
2. **Transactional outbox:** the event row is written in the same transaction as the money change,
   and a relay publishes it.
3. **CDC** on the ledger: row changes, not domain events; a second pipeline adding nothing.
4. **Brokers:** SNS+SQS (FIFO caps throughput), MSK (more to operate), Kinesis (managed,
   partitioned by key). **Topology:** one stream, or one per event family.
5. **Ordering source:** commit or timestamp order, or a sequence assigned under the user's lock.

## Decision

**Outbox (2) to one Kinesis Data Stream, on-demand, partition key `user_id`.** The 1× worst case
(\~40 MB/s) uses a fifth of the 200 MB/s on-demand ceiling in Mexico Central. Splitting by family
is deferred until needed.

- **Ordering by `user_seq`:** each outbox row stores the user's balance version written by its
  transaction. It is assigned under the balance-row lock, so it orders one user's events even when
  timestamps, instance clocks or `PutRecords` retries disagree. Market events order by
  `result_version`.
- **Relay:** P workers, each owning a `user_id` hash range, publish in `(user_seq, event_id)`
  order and never skip: they poll `published_at IS NULL`, with no high-water mark.
- **Delivery:** at-least-once; consumers dedup on `event_id`. Firehose archives the stream to S3
  (Object Lock) for replay beyond 24 h and for audit.
- **Schemas:** JSON Schema per event and version in the repo, `BACKWARD` compatibility checked in
  CI. A breaking change is a new version published in parallel for 30–60 days. Glue Schema
  Registry was rejected: no Go client, one more service.
- **Burst:** on-demand absorbs 2× the 30-day peak; beyond it, \~15 min of throttling (AWS docs,
  verified). The outbox absorbs it: events arrive late; placements are unaffected.
- **`BetRejected`:** no money moves, so it is published directly, best-effort, without `user_seq`.

## What we give up

- Writer load: 2 of the 7 rows per placement are outbox rows (measured, [`src/BENCHMARKS.md`](../../src/BENCHMARKS.md)),
  plus a relay to operate and a table to prune.
- Downstream lag can reach minutes during a record-breaking burst.
- Every consumer reads every event type and filters. Strict-order consumers must buffer on
  `user_seq` gaps.

## What would make us change our mind

- Traffic approaches \~5× (≈ 200 MB/s at 10×): split into per-family streams, or request a higher
  on-demand limit. `user_seq` still orders events across them.
- Event lag during bursts breaches what risk or regulatory reporting tolerates. Pre-scale or switch
  to provisioned mode before big matches; AWS allows two mode switches per 24 h.
