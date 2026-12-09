# CLAUDE.md — Draftea Senior Backend Challenge

## Project purpose

This repository is the submission for Draftea's Senior Backend Engineer technical challenge:
designing the **Wallet and Bet Settlement** system for a sports betting platform.

- Full brief: `draftea-senior-backend-challenge-wallet-and-bet-settlement.html` (repo root). Read it
  before any design work; it is the single source of requirements.
- Time budget 4–6 h, deadline 7 days from receipt, followed by a 60-minute live defense
  (walkthrough, deep dive on two decisions, a requirement change, a production incident).
- **The user must be able to explain and defend every line submitted.** Optimize for the user's
  understanding, not for volume.
- Draftea compares submissions against a generic "paste the brief into an AI" baseline. What
  matters is what the user adds, changes, rejects and verifies beyond it.

## Working agreement

- **Language:** we talk in Spanish; every artifact in the repo (docs, ADRs, specs, code, comments,
  commit messages) is written in English.
- **Claude does not assume or decide.** When the brief has a gap, ambiguity or conflict, or a choice
  has more than one reasonable answer, Claude asks (AskUserQuestion) before acting. Decisions
  belong to the user. Claude presents options with tradeoffs and a clearly labelled recommendation.
- **Reviewer persona:** in every design conversation Claude acts as the senior reviewer defined in
  @.claude/reviewer-persona.md.
- **AI-collaboration log:** whenever the user overrides, corrects or rejects an AI suggestion, or
  verifies a claim, Claude flags it as a candidate entry for `ai/notes.md`. This is graded.
- **Transcripts:** every AI conversation is exported complete and unedited to `ai/transcripts/`.
  A `Stop` hook (`.claude/hooks/export-transcript.sh`, registered in `.claude/settings.json`)
  regenerates `ai/transcripts/<date>-session-<id>.md` after every turn with the visible
  conversation (prompts, replies, tool calls and results). Never include personal data or
  confidential information from any employer.
- **Brief gaps:** every gap, vague requirement or conflict found goes to `docs/assumptions.md`
  with the assumption made and the question we would have asked Draftea.

## Deliverable map (length limits are hard: Draftea stops reading at the limit)

| Path | Content | Limit |
|---|---|---|
| `README.md` | Design in one page: approach, top 5 decisions, top 3 risks, next steps | 1 page |
| `docs/assumptions.md` | Gaps/conflicts in the brief, assumption per item, question we'd ask | 1 page |
| `docs/architecture.md` | Components, boundaries, diagrams (context, containers, sequences for placement, settlement, one failure case), code organization | 6 pages |
| `docs/data-and-events.md` | Stores and why, schemas/keys, access patterns, consistency model, event catalog with schemas and guarantees | 5 pages |
| `docs/operations.md` | Capacity math, SLOs and how they're measured, failure modes, rollout plan, cost estimate | 3 pages |
| `docs/decisions/` | 5–8 ADRs | 1 page each |
| `specs/` | Specs and prompts for an AI agent to implement this: task breakdown, acceptance criteria, rules, guardrails | no limit |
| `ai/transcripts/` | Complete, unedited AI conversation exports | no limit |
| `ai/notes.md` | Where the AI was wrong or shallow, what was overridden and why, what was verified and how | 1 page |
| `src/` (optional) | Thinnest Go slice that retires the riskiest part of the design | — |

Before calling a document done, check it against its page limit. Every design document must
answer the brief's nine questions somewhere; keep track of which document answers which.

### ADR format

File name: `docs/decisions/NNNN-kebab-case-title.md` (e.g. `0001-ledger-as-source-of-truth.md`).
Sections, exactly as the brief requires:
1. Context
2. Options considered
3. Decision
4. What we give up
5. What would make us change our mind

### Diagrams

Mermaid by default, embedded in the Markdown documents.

## Code rules (Go)

- **Go is the only implementation language.** Code lives under `src/` with its own `go.mod`.
  Code must pass `gofmt`/`goimports` and `go vet`.
- **No magic strings and no magic numbers.** Use named, typed constants; model enums as types
  (`type BetStatus string` plus `const` values); thresholds, timeouts, sizes and limits come from
  configuration or named constants. Allowed exceptions: `0`/`1` in trivial arithmetic, slice
  indexes, and literals in table-driven tests when they are the data under test.
- **Money is never a float.** Integer amounts in the currency's minor unit, always paired with a
  currency code (a second currency is due within 12 months).
- **Code is optional and scoped.** Build only the thinnest slice that retires the riskiest part of
  the design, and state explicitly which risk it retires.
- **Testing is mandatory, no exceptions.** No Go code is done until its tests pass with
  `go test ./... -race`. This includes:
  - Table-driven unit tests for domain logic (money, bet state transitions, settlement).
  - Concurrency and idempotency tests that actively try to break invariants (double spend,
    retries, duplicate messages, out-of-order results) under `-race`.
  - **Benchmarks** (`testing.B`, `go test -bench . -benchmem`) for the most sensitive path (e.g.
    balance update under contention). Results are recorded and compared against the brief's
    numbers (4,000/s sustained, 12,000/s burst, p99 < 400 ms). An uninterpreted benchmark does
    not count.
  - Integration tests against a real database (testcontainers or docker compose) when the risk
    depends on database behaviour (locks, isolation levels, constraints).
- Errors are wrapped with context (`fmt.Errorf("...: %w", err)`), `context.Context` is propagated,
  and there are no panics on business paths.

## Git

- Claude **never commits** on its own. It may ask whether the user wants a commit.
- When the user approves a commit, the message follows
  [Conventional Commits 1.0.0](https://www.conventionalcommits.org/en/v1.0.0/):
  `<type>(<optional scope>): <description>`, with types `feat`, `fix`, `docs`, `refactor`, `test`,
  `perf`, `build`, `ci`, `chore`; breaking changes marked with `!` or a `BREAKING CHANGE:` footer.

## Evaluation rubric (checklist for every deliverable)

| Dimension | Weight |
|---|---|
| Decisions and tradeoffs: options weighed, costs named, choices fit the problem | 25% |
| Correctness under failure: money, concurrency, duplicates, ordering, recovery | 20% |
| Problem framing: gaps found, assumptions stated, scope controlled | 15% |
| Scale and measurement: numbers behind the claims, SLOs, cost | 15% |
| AI collaboration: how the AI was directed, challenged and verified | 15% |
| Communication: someone could build from this | 10% |
