# Architecture

## 1. Context

```mermaid
flowchart LR
  app[Draftea apps] -->|HTTPS, user already authenticated by Draftea's edge| sys[[Wallet and Bet Settlement]]
  odds[Odds service] -->|price + market status feed| sys
  results[Results provider] -->|results, at-least-once, versioned| sys
  psp[Payment provider] -->|signed deposit confirmations, duplicated| sys
  sys -->|payout requests, status queries| psp
  sys -->|events: Kinesis| teams[Notifications, Bonuses, Risk, Analytics, Regulatory]
  sys -->|immutable archive: S3| reg[Regulator / auditors via Athena]
```

We own the box in the middle. Registration, KYC and authentication, odds calculation, the payment
integration internals and the consumers' systems are out of scope: the user's identity arrives
already authenticated ([G13](assumptions.md)).

**Trust at the boundary.** Money can only be created by a deposit confirmation, so the webhook
verifies the provider's signature before anything is written, and rejects replays outside the
provider's window. The results feed is authenticated the same way (mTLS or signature, per
provider). Payout requests carry our `withdrawal_id` as the provider's idempotency key, so a
retried request never pays twice.

## 2. Containers

```mermaid
flowchart TB
  subgraph MX[AWS Mexico Central, 3 AZs]
    alb[ALB] --> api[api service, Go, ECS Fargate]
    api -->|money transactions| writer[(Aurora PG writer, Multi-AZ)]
    api -->|balance reads| read[(Aurora replicas or Valkey, ADR 0007)]
    writer -.->|async, shared storage| replica[(Aurora replicas)]
    worker[worker service, Go, ECS Fargate:<br/>settlement, live acceptance,<br/>outbox relay, reconciliation, archival] --> writer
    worker --> replica
    oddsfeed[odds feed] --> api & worker
    worker -->|PutRecords| kds[[Kinesis on-demand: one events stream]]
    kds --> fh[Firehose] --> s3[(S3 Object Lock: events + ledger archive)]
    kds --> consumers[downstream teams]
    worker -->|Parquet partitions| s3
  end
  writer -.->|hourly snapshot copy| bk[(Snapshots copied to a second region)]
```

- **One codebase, two deployables.** `api` serves placement, reads, withdrawals and provider
  webhooks. `worker` runs background roles, each behind a lease, so it is safe to run N copies.
- **Single writer.** Every money change commits on the Aurora writer, Multi-AZ, through a
  bounded `pgx` pool per task. Reads go to replicas, or to Valkey if the read load demands it
  ([ADR 0007](decisions/0007-balance-reads-replicas-or-valkey.md)).
- **One region.** Multi-AZ covers the failures that 99.95% realistically meets. A regional disaster
  is handled by restoring snapshots in a second region, with an RTO of hours ([`operations.md` §5](operations.md#5-region-loss-one-region-restorable-elsewhere),
  [G19](assumptions.md)).

## 3. Modules and boundaries

The target design. [`src/`](../src/) builds only the phase 0 slice; the last column says what exists today.

| Module | Owns (tables) | Exposes | Must never | In [`src/`](../src/) today |
|---|---|---|---|---|
| `money` | none | `Money`, `Odds`, `Payout` (pure) | use floats | Built |
| `wallet` | `account_balances`, `ledger_*`, `balance_snapshots`, `deposits`, `withdrawals` | `Reserve`, `Release`, `Credit`, `Debit`, `Reverse` (take a `pgx.Tx`) | let anyone else write a balance | `Reserve` and `Balance`; the rest in phases 2 and 4 |
| `betting` | `bets` | `PlaceBet`, `DecidePending` | move money except through `wallet` | `PlaceBet` (pre-match); live in phase 1 |
| `settlement` | `market_results`, `bet_settlements`, `settlement_*` | result intake, settlement jobs | settle without a `result_version` | Not yet: phase 2 |
| `odds` | none (memory) | `Lookup(selection)` | be called over the network on the hot path | Not yet: phase 1 |
| `outbox` | `outbox` | `Append(tx, event)`, relay | publish outside a transaction (except `BetRejected`) | `Append`; the relay in phase 3 |
| `platform` | none | config, tx runner, ids, clock, observability | contain business rules | Tx runner, migrations, ids, clock, test databases |

Modules share **one transaction**, never tables. `betting` calls `wallet.Reserve(ctx, tx, ...)`
inside its own transaction. This keeps ACID without a saga, and keeps the seams along which a
module could later become a service.

## 4. Sequences

### Placement (pre-match; live adds `PENDING` and a delayed decision)

```mermaid
sequenceDiagram
  participant C as Client
  participant A as api
  participant O as odds cache (memory)
  participant DB as Aurora writer
  C->>A: POST /v1/bets (Idempotency-Key: UUIDv7)
  A->>A: validate key version and time window
  A->>O: Lookup(selection) → odds, status, age
  alt suspended, stale, or worse than requested
    A-->>C: 422 (BetRejected, best-effort)
  else ok
    A->>DB: BEGIN, SET LOCAL statement_timeout (one round trip)
    A->>DB: INSERT bets ... ON CONFLICT (user, key, key_day) DO NOTHING
    A->>DB: UPDATE account_balances ... WHERE available >= s AND debt = 0 RETURNING
    A->>DB: INSERT ledger txn + 2 entries, then 2 outbox rows
    A->>DB: COMMIT
    A-->>C: 201 bet (OPEN, or PENDING if live) + new balance
  end
```

Two simultaneous bets that together exceed the balance (brief Q1) serialize on the user's
`account_balances` row. The second guarded `UPDATE` sees the reduced balance, matches 0 rows, the
transaction rolls back, and the client gets `402`. No bet, entry or event is written for it. If a
bet waits longer than the statement timeout (a hot user's queue), it rolls back with `429`.

### Settlement of a market

```mermaid
sequenceDiagram
  participant R as Results provider
  participant W as worker (intake)
  participant DB as Aurora writer
  participant P as partition workers (P)
  R->>W: result(market, version)
  W->>DB: INSERT market_results + settlement_job (one tx)
  Note over W,DB: same version: dup · lower: stale · higher after settle: correction
  W->>P: job ready (PENDING bets are decided first, rejected if past their deadline)
  loop each partition (hash of user_id), batches of K bets
    P->>P: pre-validate in domain (pure)
    P->>DB: BEGIN · lock balances in user_id order · INSERT bet_settlements (PK guard)<br/>ledger entries · UPDATE bets WHERE status='OPEN' · outbox · COMMIT
  end
  P-->>W: progress = count of OPEN bets left (checkpoint is the bet state)
```

A market with 500,000 bets needs about 7,900 bets/s for 95% within 60 s. With K = 100 that is
about 80 commits/s spread across P workers. If a worker dies, its lease expires, and a new owner
re-selects the still-`OPEN` bets: settled bets are no-ops by primary key.

### Failure case: client timeout and retry (brief Q2)

```mermaid
sequenceDiagram
  participant C as Client
  participant A as api
  participant DB as Aurora writer
  C->>A: POST /v1/bets (key K)
  A->>DB: BEGIN ... COMMIT (succeeds)
  A--xC: response lost (client timeout)
  C->>A: retry POST /v1/bets (same key K, same body)
  A->>DB: INSERT ... ON CONFLICT DO NOTHING → 0 rows
  A->>DB: SELECT bet by (user, K, key_day), compare request_hash
  A-->>C: 200 same bet_id + current balance (no second debit)
  Note over C,A: different body under K → 409 · first attempt rejected → retry runs fresh
```

If the retry arrives **while** the first transaction is still open, it blocks on the unique index.
When the first commits, the retry follows the replay path above. If the first rolls back, the retry
proceeds as a new placement.

## 5. Code organization

What [`src/`](../src/) contains today (phase 0), and where the rest goes:

```text
src/
  cmd/demo/                     local demo CLI: runs the phase 0 scenarios against PostgreSQL
  internal/money/               Money, Odds, Payout: pure, no layers
  internal/wallet/              domain/ (ledger entries)  app/ (Reserve)  store/ (sqlc)
  internal/betting/             domain/ (bet, key_day)    app/ (PlaceBet) store/ (sqlc)
  internal/outbox/              Append, inside the caller's transaction; store/ (sqlc)
  internal/platform/            clock/, ids/ (UUIDv7), postgres/ (pool, tx, migrations,
                                partitions), pgtest/ (one database per test, invariant checks)
  db/migrations/, db/queries/   goose migrations, sqlc queries
  db/init/                      roles for the local database
  scripts/sql/                  inspection queries for the demo
  Makefile, docker-compose.yml  local workflow

Planned (specs/01-domain-and-data.md): cmd/api and cmd/worker (phase 1 on),
internal/odds (phase 1), internal/settlement (phase 2), the outbox relay (phase 3),
platform config and observability (phase 5).
```

Each business module with I/O has three layers: `domain` holds pure rules (entries, transitions,
payout; no I/O, no clock), `app` holds use cases (opens the transaction, orchestrates, writes
outbox events), and `store` holds the sqlc-generated SQL, the only place SQL runs.

**Why this structure:** the riskiest logic (money arithmetic, ledger entries, state transitions,
idempotent settlement) sits in pure `domain` packages. There it is table-tested exhaustively
without a database, and concurrency is tested separately against a real Postgres. Package-per-
module makes ownership visible; the Go compiler enforces the boundaries through `internal/` and
exported APIs.

**Patterns used:**
- modular monolith;
- double-entry ledger with a balance projection;
- guarded conditional update;
- idempotency keys (UUIDv7-partitioned);
- transactional outbox;
- read model, gated by measured read load;
- partition-by-key workers with leases;
- versioned results with compensating (reversal) entries;
- expand/contract migrations.

**Considered and left out:**

| Pattern | Why it was left out |
|---|---|
| Microservices with sagas | More failure modes than six people can carry, for no throughput gain |
| Event sourcing | The ledger already is the history; replay tooling is not needed |
| Full CQRS | One domain model; only reads are projected |
| CDC | A second pipeline duplicating the outbox |
| 2PC | Never across money |
| Per-user actors or queues | Postgres row locks already serialize a user |
| Full clean or hexagonal architecture | Ports only where real I/O exists |

## 6. Observability and alerting (proposed, not built)

Nothing in [`src/`](../src/) is instrumented yet. This is what we would add for production, and it is open
whether Draftea already runs a tool ([G14](assumptions.md)).

**Proposed tool: New Relic** (APM, dashboards, alerts), so six engineers run no Prometheus or
Grafana of their own. The code would use the New Relic Go agent (`go-agent/v3`) with its `nrpgx5` and AWS SDK v2
integrations. Aurora, Kinesis and Fargate metrics arrive through the New Relic AWS
integration (CloudWatch metric streams). Application logs stay in CloudWatch Logs in
mx-central-1.

**What we give up:**
- The agent ties the code to the vendor: leaving New Relic means re-instrumenting. To contain
  this, only `platform/observability` and the HTTP and worker middleware would import the agent;
  business modules never would.
- Cost: user licences plus ingest. See [`operations.md` §7](operations.md#7-monthly-cost-estimate-normal-month).

**Data boundary ([G14](assumptions.md)).** New Relic has no region in Mexico; its regions are US, EU and JP
(verified). Telemetry therefore carries **no `user_id` and no personal data**. It carries
`bet_id`, `txn_id`, `correlation_id` and low-cardinality labels (endpoint, mode, outcome, error
class). The agent excludes request parameters and headers, obfuscates SQL, and allow-lists custom
attributes. Per-user investigation runs in-region: CloudWatch logs and Aurora, joined by
`correlation_id`.

```mermaid
flowchart LR
  APP["api / worker tasks<br/>(Go agent)"] -->|traces, transactions,<br/>custom events| NR["New Relic (US)"]
  AWS["Aurora, Kinesis,<br/>Fargate"] -->|CloudWatch metric streams| NR
  APP -->|logs with user_id| CWL["CloudWatch Logs<br/>(mx-central-1)"]
  NR -->|critical| PAGE["on-call pager"]
  NR -->|warning| CHAT["team channel"]
```

**SLO sources** (targets are in [`operations.md` §3](operations.md#3-slos-and-how-they-are-measured)). Percentiles come from events through NRQL
`percentile()`, because agent custom metrics are summaries, not histograms.

| SLO | Source in New Relic |
|---|---|
| Placement p99 and availability | `Transaction` for `POST /v1/bets`. Business 4xx are expected errors; 5xx and timeouts count against the budget |
| Balance read p99 | `Transaction` for `GET /v1/balance` |
| Settlement lag | custom event `BetSettled.lagSeconds` |
| Event lag | custom event `OutboxPublished.lagSeconds` from the relay |
| Money drift | custom event `ReconciliationRun.driftCount` |

**Alerts.** Thresholds are configuration and get reviewed after the Aurora run.

| Alert | Condition | Severity |
|---|---|---|
| Placement error budget | burn rate 14.4× over 1 h and 5 min; 6× over 6 h | page; ticket |
| Placement latency | p99 > 400 ms for 5 min | page |
| Money drift | any `driftCount > 0` | page, with the freeze runbook ([`operations.md` §4](operations.md#4-failure-modes)) |
| Settlement | market not fully settled 5 min after its result, or any `settlement_failures` row | page |
| Event lag | p99 > 5 s for 10 min; > 15 min at any time | ticket; page |
| Withdrawals | `UNKNOWN` older than the threshold | page (payments) |
| Odds feed | feed stale beyond the threshold | page |
| Writer health | Aurora CPU > 80% for 10 min, commit latency or replica lag above threshold | ticket |
| Hot users | `ErrBusy` (429) rate above threshold | ticket |
| Telemetry spend | ingest > 80% of the monthly budget (`NrConsumption`) | ticket |

**If New Relic is down,** money is not at risk, only visibility. Two CloudWatch alarms stay as a
backstop: Aurora writer availability, and reconciliation drift (the job also publishes a
CloudWatch metric).

## 7. What we decided not to build (brief Q9)

- **Multi-region:** active-active would mean two ledgers. A warm standby would cost \~$3.7k/month
  and lose seconds of commits on failover, including withdrawals already sent to the provider.
  We keep snapshots in a second region instead ([G19](assumptions.md)).
- **An edge gateway of our own:** authentication is Draftea's existing edge. A hot user is
  contained inside the transaction by a statement timeout ([`src/BENCHMARKS.md`](../src/BENCHMARKS.md)).
- **A schema registry service:** JSON Schemas live in the repo and CI checks compatibility. Glue
  Schema Registry has no Go client.
- **A real-time house balance:** it is computed asynchronously ([ADR 0002](decisions/0002-double-entry-ledger-with-balance-projection.md)).
- **Cross-currency bets and FX:** the schema is multi-currency, the logic is single-currency ([G8](assumptions.md)).
- **Rejection audit in the ledger:** `BetRejected` is best-effort ([G9](assumptions.md)).
- **Our own odds or results logic, cash-out, bonuses accounting:** owned by other teams or out of
  scope.
- **Valkey:** not built unless measured read load exceeds what replicas carry ([ADR 0007](decisions/0007-balance-reads-replicas-or-valkey.md)).
- **Sharding:** not built; designed for, and triggered by measurement ([ADR 0001](decisions/0001-modular-monolith-on-aurora-postgresql.md)).

## 8. Where each brief question is answered

| Brief question | Answer |
|---|---|
| 1. Simultaneous bets exceeding the balance | [§4 placement](#placement-pre-match-live-adds-pending-and-a-delayed-decision); [ADR 0002](decisions/0002-double-entry-ledger-with-balance-projection.md) |
| 2. Timeout and retry | [§4 failure case](#failure-case-client-timeout-and-retry-brief-q2); [ADR 0003](decisions/0003-idempotency-keys-and-provider-dedup.md) |
| 3. Settling 500k bets, and a crash halfway | [§4 settlement](#settlement-of-a-market); [ADR 0005](decisions/0005-settlement-batched-by-user-idempotent-by-version.md); [`operations.md` §1](operations.md#1-capacity-math) |
| 4. Duplicate, out-of-order and corrected results | [ADR 0004](decisions/0004-corrections-by-reversal-and-user-debt.md), [ADR 0005](decisions/0005-settlement-batched-by-user-idempotent-by-version.md); [`data-and-events.md` §5](data-and-events.md#5-events) |
| 5. Source of truth for a balance, and how to rebuild or prove it | [ADR 0002](decisions/0002-double-entry-ledger-with-balance-projection.md); [`data-and-events.md` §2](data-and-events.md#2-money-model-and-keys) and [§4](data-and-events.md#4-consistency-model) |
| 6. Downstream events, guarantees, schema evolution | [`data-and-events.md` §5](data-and-events.md#5-events); [ADR 0006](decisions/0006-transactional-outbox-to-kinesis.md) |
| 7. What breaks first at 10× | [`operations.md` §2](operations.md#2-what-breaks-first-at-10-brief-q7) |
| 8. Code organization and patterns | [§5](#5-code-organization) |
| 9. What we did not build | [§7](#7-what-we-decided-not-to-build-brief-q9) |
