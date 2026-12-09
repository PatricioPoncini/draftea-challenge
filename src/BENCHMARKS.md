# Benchmarks: placement path and balance reads

## Setup (AC-18)

- **Host:** Apple M5, 10 cores, 16 GB. Docker Desktop VM with 10 CPUs and 7.7 GiB.
  The Go client and PostgreSQL share the machine, and every query crosses Docker's port forwarding.
- **PostgreSQL 16.16** (`postgres:16`): `shared_buffers=1GB`, `max_connections=400`,
  `synchronous_commit=on`, `wal_level=replica`; everything else at defaults. Aurora cannot run
  locally, and Aurora PostgreSQL shares this engine's locking, MVCC, unique indexes and timeouts,
  so it is the closest stand-in without AWS: the correctness results carry over, the absolute
  numbers do not (see "What these numbers do not prove about Aurora").
- **Data:** 100,000 funded users (`BulkSeed`, balanced deposits). Stake 100, odds 2.5.
- **Scenarios** (constants in `internal/betting/app/placebet_bench_test.go`):
  - **uniform:** random user, 80 goroutines (parallelism 8 × 10 procs).
  - **hot_user:** 10% of requests go to one user, 80 goroutines.
  - **burst:** uniform, ramped from 10 to 320 goroutines, each with its own connection.
- **Latency:** each placement is timed end to end (`BEGIN` to `COMMIT`), and percentiles come
  from the exact sorted samples, not from averages.
- **Statement timeout:** 100 ms per placement statement (`DefaultStatementTimeout`). A bet that
  waits longer gets `ErrBusy` (429). The `busy_%` column is that share.
- **Run:** `go test -run '^$' -bench . -benchtime 5s ./...` on 2026-12-08. Runs on the same day
  agreed within ±7%, but runs hours apart drifted by up to 22% on this laptop: the read benchmark,
  whose code did not change, fell from 46.7k to 36.4k reads/s. Compare scenarios only within one
  run.

## Results

| Scenario | Goroutines | Placements/s | p50 ms | p95 ms | p99 ms | busy % | Rows/placement |
|---|---|---|---|---|---|---|---|
| uniform | 80 | 5,166 | 15.1 | 20.6 | 25.2 | 0 | 7.0 |
| hot_user | 80 | 4,288 (hot user: 156) | 9.6 | 15.7 | **76.5** | 6.4 | 7.0 |
| burst p=1 | 10 | 3,072 | 3.1 | 4.2 | 5.3 | 0 | 7.0 |
| burst p=4 | 40 | 4,281 | 9.0 | 12.7 | 17.0 | 0 | 7.0 |
| burst p=8 | 80 | 4,514 | 16.5 | 23.9 | 53.1 | 0 | 7.0 |
| burst p=16 | 160 | 4,541 | 31.5 | 61.6 | 112.0 | 0.05 | 7.0 |
| burst p=32 | 320 | 4,495 | 60.4 | 132.6 | 177.1 | 1.7 | 7.0 |

| Read benchmark | Goroutines | Reads/s | p99 ms |
|---|---|---|---|
| `BenchmarkReplicaBalanceRead` (PK, read-only connection) | 160 | 36,442 | 9.8 |

An earlier run on the same day, before the statement timeout existed, saturated at \~5,800/s.

## Interpretation (AC-19, AC-20)

**Rows per placement: 7.0, measured.** That is 1 bet, 1 ledger transaction, 2 entries, 1 balance
update and 2 outbox rows, the figure [`docs/operations.md`](../docs/operations.md) uses in its capacity math.

**Throughput against 4,000/s and 12,000/s.** The local server saturates at about
**4,500–5,800 placements/s**, depending on the host's state. It clears the 4,000/s average and
falls short of the 12,000/s burst. Past 80 goroutines throughput is flat, and only latency grows
(Little's law: p50 doubles with every doubling of concurrency). At 320 concurrent transactions the
p99 is 177 ms, below the 400 ms SLO. The statement timeout starts shedding there (1.7% busy): under
saturation it trades a few fast 429s for a bounded tail.

**What the bottleneck is, measured rather than assumed.** It is neither PostgreSQL's CPU nor the
fsync of the WAL:
- During the burst run PostgreSQL used about 3.2 of its 10 CPUs (`docker stats`).
- Sampling `pg_stat_activity` showed `Client:ClientRead` as the top wait (62% of samples), ahead of
  `LWLock:WALWrite` (30%) and `IO:WALSync` (1%).
- Switching off `synchronous_commit` moved throughput by only 3% (5,622 → 5,794/s).

The limit is **round trips**. A placement makes 7 of them (`BEGIN`, 5 statements, `COMMIT`), each
across Docker Desktop's network proxy (`com.docker.backend` at about 230% CPU), with the client on
the same machine. On Aurora the round trip is shorter in absolute terms, but the commit is a
cross-AZ quorum write. Shortening the per-transaction path is the first lever, before any
instance resizing.

**Hot user: the row-lock ceiling and how it is protected (AC-20).**
- **The ceiling.** One user sustains about **370 placements/s** when bets queue freely. The
  balance row stays locked from the guarded `UPDATE` until `COMMIT`, four round trips later, so
  one user's bets run strictly in sequence.
- **Without protection,** 10% of traffic on that row pushes the whole scenario's **p99 to 448 ms,
  over the SLO**.
- **What we tried first, and why it failed.** `lock_timeout = 100 ms` changed nothing: p99 stayed
  at 498 ms with 0% rejected (same session). Sampling `pg_stat_activity` showed why: a queued
  `UPDATE` waits on several transactions in turn (`Lock:transactionid`, `Lock:tuple`,
  `LWLock:LockManager`). `lock_timeout` bounds each wait, not their sum.
- **What works.** A `statement_timeout` of 100 ms, sent with `BEGIN` so it costs no round trip,
  bounds the total.
  - Measured in the same session: hot-scenario **p99 498 → 78 ms**, total throughput **3,197 →
    4,386/s**.
  - The hot user is held to \~155 accepted bets/s, and its excess gets `ErrBusy` (6.4% of all
    requests, all of them the hot user's).
  - This replaces a per-user rate limit at an edge gateway.
- **Still open:** writing the ledger and outbox rows *before* the guarded `UPDATE` would cut the
  lock hold to one round trip and raise the ceiling. It is not implemented, because it reorders
  the transaction that [ADR 0002](../docs/decisions/0002-double-entry-ledger-with-balance-projection.md) describes.

**Balance reads.** 36,000–47,000 PK reads/s at p99 8–10 ms from a single local server that also
runs the client. That is not evidence for 240,000 reads/s on Aurora replicas. Only the Aurora run below
decides [ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md).

**What these numbers do not prove about Aurora.**
- **Commit path:** Aurora acknowledges a commit after 4 of 6 storage copies across 3 AZs. Commit
  latency will differ from a local disk, in either direction, depending on concurrency.
- **Network:** client and server will not share a host. Round-trip time will differ, and so will
  the throughput the round-trip bottleneck allows.
- **Instance size:** `db.r6g.4xlarge` (16 vCPU) is not the M5 VM, so the CPU headroom seen here
  does not transfer.
- **Connections:** production runs more tasks against one writer. Pool sizes must keep the total
  under the instance's connection limit.
- **Data volume:** 100k users and a few hundred thousand bets fit in `shared_buffers`. Production
  partitions and indexes are larger.

The local run is not a go/no-go. It validates the harness, the 7-row cost and the hot-row
ceiling, and it shows that round trips are the variable to watch on Aurora.

## Aurora run plan (AC-21)

- **Instances (mx-central-1, on-demand, verified prices):** `db.r6g.4xlarge` writer at $2.184/h and
  one `db.r6g.2xlarge` reader at $1.092/h, so **$3.28/h**. A first estimate of "about $2/h"
  covered the writer only; the spec now carries this figure. Add an ARM load-generator instance in the same AZ, which is
  not priced here.
- **Duration:** 2 hours. That is about 30 min of setup and seeding, then each scenario at
  `-benchtime 60s` and three repetitions, then the read benchmark against the reader endpoint.
  Total about **$7** of database time.
- **How:** `BENCH_DATABASE_URL=<writer endpoint> go test -run '^$' -bench PlaceBet -benchtime 60s
  -count 3 ./internal/betting/app/`, then `BENCH_DATABASE_URL=<reader endpoint>` for
  `BenchmarkReplicaBalanceRead`. The read benchmark must be pointed at a database that was seeded
  through the writer: today it seeds itself, so for Aurora the seeding step has to run against
  the writer first.
- **Collect:** CloudWatch `CommitLatency`, `CPUUtilization`, `DBLoad` by wait event (Performance
  Insights), and `WriteIOPS`, which feeds the Standard vs I/O-Optimized decision.
- **Go/no-go:**
  - **Writer:** ≥ 12,000 placements/s at p99 < 400 ms in the burst scenario. Otherwise sharding
    by `user_id` ([ADR 0001](../docs/decisions/0001-modular-monolith-on-aurora-postgresql.md)) is scheduled, after first trying to shorten the transaction path
    (fewer round trips).
  - **Replicas:** if 1–2 readers serve 240,000 reads/s at p99 < 100 ms, Valkey is not built
    ([ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md)).
