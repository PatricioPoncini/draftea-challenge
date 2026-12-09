# Phase 1: placement API, odds validation, live acceptance

**Risk retired:** that price validation and the live acceptance delay cannot fit p99 < 400 ms, or
that a moved price or a suspended market gets accepted.

**ADRs:** [0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md), [0006](../docs/decisions/0006-transactional-outbox-to-kinesis.md), [0008](../docs/decisions/0008-odds-validation-and-live-acceptance.md). **Depends on:** phase 0.

## Tasks

### P1-1 Odds cache (`internal/odds`)

A consumer of the odds feed ([G3](../docs/assumptions.md)) keeps, in memory, per selection: the current odds, the market
status (`OPEN` or `SUSPENDED`) and `updated_at`. It is safe for concurrent reads; use a
copy-on-write map or sharded `RWMutex`, and justify the choice with a benchmark.

Acceptance:
- **AC-1** `Lookup(selection)` returns `ErrPriceStale` when `now − updated_at` exceeds the
  configured staleness bound.
- **AC-2** The instance reports *not ready* until the cache has caught up with the feed (readiness
  probe). It serves no placements before that.
- **AC-3** `BenchmarkLookup` under `RunParallel` with concurrent feed updates shows lookups far
  below 1 ms at p99. Interpret the result against the 400 ms budget.

### P1-2 Price policy (`betting/domain`)

`Accept(requested, current Odds) bool` returns true when `current >= requested`, which means equal
or better for the user ([ADR 0008](../docs/decisions/0008-odds-validation-and-live-acceptance.md)). It is a pure function with table-driven tests. The bet stores
the **current** server odds, never the requested ones.

### P1-3 HTTP API (`cmd/api`, `net/http` with Go 1.22+ routing)

| Method and path | Purpose |
|---|---|
| `POST /v1/bets` | Place a bet. `Idempotency-Key` header (UUIDv7) required. User identity arrives authenticated from Draftea's edge ([G13](../docs/assumptions.md)). |
| `GET /v1/bets/{bet_id}` | Bet status, used to poll live `PENDING` bets. |
| `GET /v1/balances/{currency}` | Balance, served by the read path (phase 5). |

Responses:
- `201` with the bet and the new balance: pre-match `OPEN`, live `PENDING`.
- `200` with the stored bet on an idempotent replay.
- `402` with `insufficient_funds`.
- `403` with `debt_outstanding` ([ADR 0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md)).
- `409` with `idempotency_conflict`.
- `429` with `busy` when the placement exceeds its statement timeout, typically a hot user
  (`ErrBusy`, phase 0). The client retries with the same key.
- `422` with `price_changed`, `market_suspended` or `price_stale`.

Error codes are typed constants, not inline strings.

Acceptance:
- **AC-4** An end-to-end test (httptest plus the docker compose PostgreSQL) covers each response code.
- **AC-5** A load test at the phase 0 rates keeps server-side p99 < 400 ms. The measurement is
  taken at the handler, excluding the network.

### P1-4 Live `PENDING` and the acceptance worker

- **Live placement:** the bet is created as `PENDING`, with `decide_by` = placed time + the sport's
  delay + a grace period, and the stake is reserved, in one transaction ([ADR 0008](../docs/decisions/0008-odds-validation-and-live-acceptance.md)).
- **Acceptance worker:** after the per-sport delay (from config), it re-checks the price and the
  market status.
  - If they pass: `OPEN`, with a `BetAccepted` event.
  - If not: `REJECTED`, plus a `bet_release` ledger transaction, a `BalanceChanged` event and a
    `BetRejected` event.
  - Each decision is its own transaction, with a guarded update `WHERE status = 'PENDING'`.

Acceptance:
- **AC-6** A `PENDING` bet whose market suspends during the delay ends `REJECTED`, with its funds
  back in `available`. I-1, I-2 and I-4 hold.
- **AC-7** A worker crash mid-batch, followed by a restart, decides each `PENDING` bet exactly once.
- **AC-8** The p99 of the time from `PENDING` to a decision is measured and exported as a metric.
- **AC-8b** With the acceptance worker stopped, a `PENDING` bet past `decide_by` is rejected by the
  next settlement job of its market (phase 2), never left blocking it.

### P1-5 `BetRejected` (best-effort)

Placements rejected for business reasons (funds, price, suspension) are published directly to
Kinesis **outside** any transaction, with a bounded timeout. If publishing fails, the failure is
logged and counted, and the placement response is not delayed.

Acceptance:
- **AC-9** With Kinesis unavailable, placement latency and outcomes are unchanged, and the
  `bet_rejected_publish_failures_total` metric increments.
