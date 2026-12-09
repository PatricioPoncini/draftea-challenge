# Implementation specs for an AI coding agent

These specs turn the design ([`docs/`](../docs/)) into work an AI agent can implement under human review. They
are written for an agent that has never seen the conversation that produced the design.

## How to run a task

1. Start a fresh agent session per task. Give it, in this order:
   - [`specs/00-guardrails.md`](00-guardrails.md): non-negotiable rules;
   - [`specs/01-domain-and-data.md`](01-domain-and-data.md): types, invariants, schema, state machines;
   - the phase file containing the task;
   - the ADRs that file references.
2. Use the prompt template below. The agent must **plan first** and wait for approval.
3. The human reviews the plan, then the diff, then the test output. Nothing merges on the agent's
   own claim that it works: CI output is the evidence.
4. If the agent finds a gap or contradiction in the specs, it stops and asks. It does not resolve
   the gap itself (guardrail G-1).

## Phases

Each phase retires a named risk, and phases are ordered by risk, not by feature.

| Phase | File | Risk it retires | Depends on |
|---|---|---|---|
| 0 | [`phase-0-risk-slice.md`](phase-0-risk-slice.md) | A single Aurora writer cannot sustain the placement burst; the balance invariant breaks under concurrency or retries | — |
| 1 | [`phase-1-placement-api.md`](phase-1-placement-api.md) | Odds validation and live `PENDING` flow cannot fit p99 < 400 ms | 0 |
| 2 | [`phase-2-settlement.md`](phase-2-settlement.md) | 500k-bet markets miss the 60 s / 5 min SLO, or pay twice on duplicates and corrections | 0 |
| 3 | [`phase-3-outbox-and-events.md`](phase-3-outbox-and-events.md) | Downstream teams miss or misorder money events | 0 |
| 4 | [`phase-4-payments.md`](phase-4-payments.md) | Duplicate deposits credit twice; uncertain withdrawals pay twice | 0, 3 |
| 5 | [`phase-5-reads-reconciliation-retention.md`](phase-5-reads-reconciliation-retention.md) | Balance reads overload the writer; ledger drift goes unnoticed; storage cost grows unbounded | 0–4 |

Phase 0 is what the optional [`src/`](../src/) slice of this repository implements.

## Global definition of done (every task)

- `gofmt -l` prints nothing; `go vet ./...` is clean; `sqlc generate` produces no diff.
- `go test ./... -race` passes, including the integration tests (PostgreSQL 16 from [`src/docker-compose.yml`](../src/docker-compose.yml)).
- Every acceptance criterion of the task is covered by at least one named test. The PR lists
  `criterion → test name`.
- No guardrail in [`00-guardrails.md`](00-guardrails.md) is violated. The PR states this explicitly, rule by rule for
  the money rules.
- Benchmarks, when the task has them, are reported **with interpretation** against the brief's
  numbers (4,000/s sustained, 12,000/s burst, p99 < 400 ms).

## Prompt template

```text
You are implementing task <ID> of the Draftea wallet and settlement system, in Go.

Read, in order: specs/00-guardrails.md, specs/01-domain-and-data.md, specs/<phase file>,
and the ADRs it references under docs/decisions/. Treat them as the only source of requirements.

Step 1 — Plan. Reply with: the files you will create or change, the tests that prove each
acceptance criterion (by name), and any gap or contradiction you found in the specs. Do not write
code yet. Stop and wait for approval.

Step 2 — After approval, implement test-first: write the failing tests for the acceptance
criteria, then the code. Run gofmt, go vet, sqlc generate and go test ./... -race.

Step 3 — Report: the criterion → test mapping, the full test output, benchmark results with
interpretation if any, and every place you had to make a choice the specs did not make.

Never weaken, skip or delete a test to make it pass. Never change a guardrail. If blocked, stop and
ask.
```
