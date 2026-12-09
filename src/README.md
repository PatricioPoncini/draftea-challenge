# Phase 0 slice: money integrity under concurrency

**Risk retired:** that the single-writer ledger design ([ADR 0001](../docs/decisions/0001-modular-monolith-on-aurora-postgresql.md), [0002](../docs/decisions/0002-double-entry-ledger-with-balance-projection.md), [0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md)) loses, creates or
double-spends money under concurrent bets, retries and duplicate keys, and the first measured
answer to whether one PostgreSQL writer can carry the placement path.

What is built ([`specs/phase-0-risk-slice.md`](../specs/phase-0-risk-slice.md)): money and odds as integers, the double-entry
reserve with its guarded update, `PlaceBet` with UUIDv7 idempotency keys and daily partitions,
the statement timeout that contains hot users, the outbox rows with their per-user `user_seq`,
and the concurrency tests and benchmarks. No HTTP, settlement or relay.

## Run

Needs Docker and Go. From [`src/`](./):

```sh
make help     # every target
make up       # PostgreSQL 16 on localhost:55432
make test     # unit + integration with -race (about 20 s)
make bench    # benchmarks, see BENCHMARKS.md
make lint     # golangci-lint in Docker (forbidigo bans floats)
```

## Try it locally

There is no HTTP API (phase 1). `cmd/demo` runs each scenario through the real `PlaceBet`
against a `wallet_demo` database, as the `wallet_app` role, and prints the user it created:

| Target | What it shows |
|---|---|
| `make demo-bet` | One bet: 7 rows in one commit. `STAKE=` (centavos) and `USER_ID=` reuse a user, e.g. to see a rejection that writes nothing |
| `make demo-retry` | Same key twice: the stored bet comes back, no second debit. Same key, other stake: conflict (409) |
| `make demo-double-spend` | 50 concurrent bets of 1.00 against 10.00: exactly 10 accepted, no overdraft |
| `make demo-hot-user` | Balance row held elsewhere: busy (429) in \~100 ms, nothing written, the retry succeeds |
| `make demo-midnight` | Key created at 23:59:59, retried at 00:00:05: the same bet |

Then look at the rows:
- `make inspect USER_ID=<uuid>`: the balance, bets, ledger with a running sum, and outbox events
  in relay order;
- `make invariants`: I-1, I-2, I-4 and the `user_seq` check over every user (empty results mean
  they hold);
- `make psql` for anything else, or `make demo-all` for everything in sequence.

Each scenario checks its own claim and exits non-zero if it does not hold.
`TestScenariosHoldTheirClaims` runs them all with the other tests, so the demo cannot drift from
the code.

Each integration test creates and drops its own database. `TEST_DATABASE_URL` and
`BENCH_DATABASE_URL` point them elsewhere (for example Aurora) without code changes. Tests fail,
never skip, when the database is unreachable.

Queries are generated with sqlc from `db/queries` (`docker run --rm -v "$PWD":/src -w /src
sqlc/sqlc:1.30.0 generate`). Migrations are embedded and applied with goose.

## Where each acceptance criterion is proven

| AC | Test |
|---|---|
| 1–3 | `internal/money/money_test.go` |
| 4 | `.golangci.yml` (`forbidigo`; verified with a probe file that it rejects `float64`) |
| 5, 6, 7 | `internal/platform/postgres/postgres_test.go`; 6 also end to end in `TestRetryAfterMidnightReplaysTheOriginalBet` |
| 8 | `internal/wallet/domain/ledger_test.go` |
| 9, 9b | `internal/wallet/app/wallet_test.go` |
| 10–13 | `internal/betting/app/placebet_test.go` |
| 13b | `TestHotUserFailsFastInsteadOfQueueing` (statement timeout, no sleeps) |
| 14–17 | `TestDoubleSpend`, `TestRetryStorm`, `TestMixedLoadKeepsInvariants` (with the `user_seq` check; barriers, no sleeps) |
| 18–21 | [`BENCHMARKS.md`](BENCHMARKS.md) |

The tests were checked against mutations. Removing `AND debt = 0` from the guarded update fails
AC-9b. Removing `ON CONFLICT ... DO NOTHING` fails the retry-storm and midnight tests. Writing a
constant `user_seq` fails the sequence check.
