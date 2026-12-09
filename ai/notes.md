# AI collaboration notes

Claude Code acted as a Socratic reviewer ([persona](../.claude/reviewer-persona.md)) that never
decided: every choice came back as options with a recommendation. Transcripts:
[`ai/transcripts/`](transcripts/), exported after every turn.

## My proposals that changed under challenge

| Topic | I proposed | Outcome |
|---|---|---|
| Balance | Sum of records + conditional `UPDATE` | Ledger + projection in one transaction ([ADR 0002](../docs/decisions/0002-double-entry-ledger-with-balance-projection.md)). |
| House | A balance row | Hot row; entries only, enabling sharding ([ADR 0001](../docs/decisions/0001-modular-monolith-on-aurora-postgresql.md)). |
| Events | Outbox **and** CDC | Redundant. CDC dropped ([ADR 0006](../docs/decisions/0006-transactional-outbox-to-kinesis.md)). |
| Idempotency | Key table with TTL | TTL double-credits late retries; permanent dedup ([ADR 0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md)). |
| Region | us-east-1, "cheaper" | Mexico Central costs only \~5% more; moved. |

## Where I overrode or corrected the AI

- **Batch failure:** I rejected bisection; one bad bet must not delay the others. Per-bet fallback,
  no savepoints (64-subtransaction cache) ([ADR 0005](../docs/decisions/0005-settlement-batched-by-user-idempotent-by-version.md)).
- **Rejected outcomes are not stored**, despite the AI's warning: a retry after a deposit should
  succeed ([ADR 0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md)).
- **Replicas before Valkey**, despite its cost argument ([ADR 0007](../docs/decisions/0007-balance-reads-replicas-or-valkey.md)).
- **Debt blocks betting** and credits repay it first; the AI's specs let indebted users bet.
- **Simplified to the brief:** after an audit I requested, I cut Kong, the warm standby,
  RDS Proxy, Glue and two of three streams (\~$15.7k → \~$12k/month), reversing two of my
  choices.
- **New Relic Go agent** over the AI's OpenTelemetry recommendation; lock-in is contained to
  `platform/observability` ([architecture §6](../docs/architecture.md#6-observability-and-alerting-proposed-not-built)).
- **Thinnest slice:** I cut later-phase pieces from phase 0.
- **Docs ahead of the code:** I found the architecture presenting `settlement`, `odds` and
  observability as built, and two tables missing; it now states what exists in [`src/`](../src/).
- **Rendering:** I found three broken diagrams (`;` ends a statement), the cost estimate struck
  through (two `~` strike text) and unlinked references (§5, [G19](../docs/assumptions.md)). All fixed and
  checked by script.

## Where the AI was wrong

- `UNIQUE (user_id, key)` on a time-partitioned `bets` table enforces nothing across partitions.
  Fixed with UUIDv7-derived partitions ([ADR 0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md)).
- Debt ledger entries that did not sum to zero, and burst event volume counted twice (48 → 24 MB/s).
- **Its float ban did not ban floats:** `forbidigo` with `analyze-types` let `float64` through.
  Found with a probe file.
- **Its bottleneck guess, WAL fsync, was wrong:** `synchronous_commit=off` gave +3%; `ClientRead`
  waits dominated, so round trips are the limit.
- The Aurora run was priced at "$2/h"; with the replica it is $3.28/h.
- **Its own audit found two design holes:** per-user order broken by a timestamp taken before
  the lock (now `user_seq`), and archival breaking reconciliation (now snapshots).
- **It claimed `lock_timeout` contains a hot user:** measured p99 stayed at 498 ms, because the
  waits are serial. `statement_timeout` cut it to 78 ms.
- Its transcript hook silently stopped exporting (SIGPIPE under `pipefail`).

## Verified, and how

- **Prices:** AWS Price List API and newrelic.com/pricing (2026-12-08).
- **AWS and New Relic docs:** Kinesis on-demand limits (200 MB/s in Mexico Central), Global
  Database RPO, I/O-Optimized switch rules, no New Relic region in Mexico.
- **Tests that can fail:** removing `AND debt = 0` or `ON CONFLICT`, or writing a constant
  `user_seq`, makes the suite fail. Each demo scenario also checks its own claim.
- **Not verified:** Aurora throughput and replica reads (pending the Aurora run).
