# Operations

## 1. Capacity math

| Flow | Peak sustained | Burst / worst case | Derivation |
|---|---|---|---|
| Placements | 4,000 tx/s | 12,000 tx/s for 60 s | brief |
| Rows written per placement | 7 | | bet, ledger txn, 2 entries, balance update, 2 outbox |
| Writer row writes from placement | 28k/s | 84k/s | × 7 |
| Settlement of a 500k market | | 7,900 bets/s ≈ 63k rows/s, 80 commits/s (K = 100) | 95% × 500k / 60 s × \~8 rows |
| **Writer worst case** | | **\~150k rows/s**: burst on one match while another market settles | sum; this is the Aurora go/no-go test (phase 0 AC-21) |
| Balance reads | 80k/s | 240k/s | 20 × placements |
| Concurrent writer transactions | \~20 | \~60 | Little's law, at an *assumed* 5 ms per transaction |
| Events | \~8k/s ≈ 8 MB/s | \~24 MB/s burst; \~40 MB/s if a big market settles at the same time | 2 events per placement, 2 per settlement, \~1 KB each |
| Ledger growth | \~1.5 TB/month | | \~1.5 KB per bet lifecycle × 1B bets/month ([G7](assumptions.md)) |

The writer numbers are arithmetic; **whether Aurora sustains them is unmeasured**. Phase 0
benchmarks locally and defines the Aurora run.

## 2. What breaks first at 10× (brief Q7)

At 10× the load (40k/s sustained, 120k/s burst, \~1.5M rows/s worst case), in the order we expect
things to fail:

1. **Commit throughput of the single Aurora writer (WAL, CPU).** Fix: shard by `user_id` into N
   clusters. The design already allows it: no cross-user transactions, house accounts are
   entries-only, and every table carries `user_id` ([ADR 0001](decisions/0001-modular-monolith-on-aurora-postgresql.md)). Settlement fans out per shard.
2. **Kinesis on-demand in Mexico Central caps at 200 MB/s per stream.** At 10×, burst events
   reach \~400 MB/s; the 10 GB/s cap applies only to the largest regions (AWS docs, verified). Fix,
   before reaching 5×: split the single stream by event family (`user_seq` keeps per-user order
   across them) or request a limit increase ([ADR 0006](decisions/0006-transactional-outbox-to-kinesis.md)).
3. **Balance reads at 2.4M/s exceed the 15-replica maximum.** Fix: Valkey becomes mandatory (ADR
   0007, branch B) and is scaled by shards.
4. **Hot users stay bounded by one row.** 10× more users does not change a single user's ceiling.
   The placement statement timeout contains it: the hot user gets `429`, and everyone else's
   latency is unaffected (measured, [`src/BENCHMARKS.md`](../src/BENCHMARKS.md)).

## 3. SLOs and how they are measured

| SLO | Target | Measured by (metric, source) |
|---|---|---|
| Placement latency | p99 < 400 ms, server-side | `Transaction` duration of `POST /v1/bets`, from request read to response written |
| Placement availability | 99.95% monthly | Ratio of placement requests answered 2xx or business 4xx, over all requests (5xx and timeouts fail), from the ALB plus handler logs; the error budget is 0.05% of requests |
| Settlement | 95% of a market's bets < 60 s, 100% < 5 min | `BetSettled.lagSeconds`, from the first receipt of the result to the settle commit ([G11](assumptions.md)) |
| Balance read latency | p99 < 100 ms | `Transaction` duration of `GET /v1/balance` |
| Event lag | p99 < 5 s; < 15 min in a record burst | `OutboxPublished.lagSeconds`, from commit to Kinesis ack |
| Money correctness | 0 drift | `ReconciliationRun.driftCount` (I-1, I-2, I-4); any non-zero value pages |

In the proposed setup they are collected in New Relic (not built yet). Alert rules, severities
and the data boundary are in [`architecture.md` §6](architecture.md#6-observability-and-alerting-proposed-not-built).

## 4. Failure modes

| Failure | Effect | Detection | Response |
|---|---|---|---|
| Aurora writer or AZ loss | Placement 5xx for < 60 s, often < 30 s (AWS docs, verified); no committed transaction lost | Error rate, failover event | Automatic failover; clients retry with the same key, which is safe |
| Region loss | Outage for hours | Health checks | Restore in the second region ([§5](#5-region-loss-one-region-restorable-elsewhere)) |
| Kinesis throttling | Events late, money unaffected | `OutboxPublished.lagSeconds` | The outbox absorbs it; pre-scale for known big matches |
| Odds feed stalls | Placements rejected with `price_stale` (fail closed) | Feed age | Page trading and on-call |
| Duplicate or out-of-order result | No-op | stale-result counter | None needed |
| Acceptance worker down | Live bets stay `PENDING` | `PENDING` age | Settlement rejects bets past `decide_by`; never blocks a market |
| Settlement worker crash | That partition pauses until its lease expires | Job progress | A new owner resumes from the `OPEN` bets |
| Poisoned bet | One bet unsettled, funds held | `settlement_failures` | Runbook: fix, then `worker resettle` |
| Payment provider timeout | Withdrawal `UNKNOWN`, funds held | Age of `UNKNOWN` | Status query or provider reconciliation; never auto-release |
| Read path outage | Balance reads shed with 503 | Read errors | Fallback to replicas, never to the writer |
| Bot or hot user | That user's bets queue on its row | `ErrBusy` rate | `429` from the statement timeout; other users unaffected |
| Reconciliation drift | Potential money error | Drift alert | Runbook: freeze the user's withdrawals; find the first `BalanceChanged` event (S3 archive) that diverges from the ledger's running sum; fix the root cause; rebuild the projection from the ledger with an audited command; never a hand-written `UPDATE` |

## 5. Region loss: one region, restorable elsewhere

- **Multi-AZ is the availability design.** Aurora's storage writes each commit across 3 AZs, so
  an AZ or writer failure costs < 60 s of errors and no committed money. That is what 99.95%
  needs: the budget is about 22 minutes a month.
- **A regional disaster is a restore, not a failover.**
  - AWS Backup copies Aurora snapshots hourly to a second region (an estimate: RPO about 1 h).
  - The S3 archives replicate there continuously.
  - RTO is a few hours: restore, deploy, switch DNS. A restore drill runs every quarter.
- **Why not a warm standby:**
  - it costs \~$3.7k/month;
  - its asynchronous replication loses seconds of commits on every failover, including
    withdrawals already sent to the provider, which could then be paid twice;
  - it is one more system for six engineers to drill.
- **After a restore, money is reconciled before it moves:**
  - withdrawals stay frozen until every recent `withdrawal_id` is checked with the provider;
  - deposits re-arrive from the provider, deduplicated by `(provider, provider_tx_id)`;
  - bets after the restore point are rebuilt from the replicated event archive, or voided and
    refunded ([G19](assumptions.md)).

## 6. Rollout plan

1. **Pre-production gates:**
   - the Aurora benchmark (phase 0 AC-21) at ≥ 12k placements/s with p99 < 400 ms, while a 500k
     settlement runs;
   - a 500k-bet settlement drill;
   - a restore drill in the second region.
2. **Blue/green with canary** on ECS through CodeDeploy: 5% → 25% → 100% of traffic. Automatic
   rollback on placement p99, the 5xx rate or reconciliation drift.
3. **Database changes are expand/contract.** Blue and green share the database, so each release
   only adds (columns, tables), backfills, and removes the old shape in a later release.
4. **Workers:** the new version first acquires a fraction of the partition leases, which acts as a
   canary by user range.
5. **Kill switches**, as runtime configuration: live betting, settlement concurrency, placement
   statement timeout, read-path branch.

## 7. Monthly cost estimate (normal month)

Unit prices come from the AWS Price List API (on-demand) and newrelic.com/pricing, both
retrieved 2026-12-08. The volumes are our
assumptions ([G7](assumptions.md)), and the I/O counts are **estimates until measured**.

| Item | Basis | USD/month |
|---|---|---|
| Aurora instances (MX) | writer + failover replica r6g.4xlarge ($2.184/h) + r6g.2xlarge ($1.092/h) | 3,990 |
| Aurora storage + I/O (MX, Standard) | 4.5 TB × $0.105 + \~10.5B I/O × $0.21/M (estimated 10 I/O per bet) | 2,680 |
| Read path | +1 r6g.2xlarge replica ($797) or Valkey 6 × r7g.large ($806) | 800 |
| Kinesis on-demand, 1 stream | 4.2 TB in × $0.084 + \~29 TB read × $0.042 (\~7 readers, each reads every event) + stream-hours | 1,630 |
| Firehose + S3 archives (year 1) | 4.2 TB × $0.03045; S3 Glacier IR $0.0042/GB | 230 |
| Compute (Fargate ARM), ALB, NAT | \~15 baseline tasks + live pre-provisioning; \~40 LCU | 1,090 |
| CloudWatch Logs | \~1.5 TB × $0.50 (read logs sampled) | 750 |
| New Relic (Standard, proposed) | 5 full users ($10 + 4 × $99) + 1 core ($49); \~600 GB APM ingest (estimate) − 100 GB free, × $0.40 | 655 |
| Second-region snapshot copies | \~4.5 TB of backup storage + incremental transfer (estimate, prices not verified) | 150 |
| **Total** | | **\~12,000** |

**Levers:**
- 1-year reserved Aurora instances save \~34% (verified in us-east-1), about **−$1.4k → \~$10.6k**.
- If measured I/O exceeds \~25% of the Aurora bill (our estimate is \~36%), switch to I/O-Optimized.
  That switch is allowed once every 30 days, with no downtime (AWS docs, verified).
- Archiving after 90 days avoids \~$9k/month of Aurora storage by year 5.
