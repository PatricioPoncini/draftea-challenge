# Domain model, invariants and schema

This is the shared reference for every phase. The design rationale lives in [`docs/decisions/`](../docs/decisions/);
this file is the implementable contract.

## Code layout

```text
src/
  go.mod                      module draftea/wallet
  cmd/api/                    HTTP server: placement, balance reads, withdrawals, provider webhooks
  cmd/worker/                 settlement, live-acceptance, outbox relay, reconciliation, archival
  cmd/demo/                   local demo CLI for the phase 0 scenarios (exists)
  internal/money/             Money, Currency, Odds, payout arithmetic (pure)
  internal/wallet/            accounts, ledger, deposits, withdrawals, debt
    domain/ app/ store/
  internal/betting/           placement, idempotency, bet lifecycle, live acceptance
    domain/ app/ store/
  internal/settlement/        result intake, fan-out, batches, corrections
    domain/ app/ store/
  internal/odds/              odds feed consumer + in-memory price cache
  internal/outbox/            outbox writer (in-tx) and relay to Kinesis
  internal/platform/          config, db pool + tx runner, http, ids, clock, observability,
                              pgtest (one database per integration test)
  db/migrations/              goose migrations
  db/queries/                 sqlc query files, one per module
  scripts/sql/                inspection queries (`make inspect`, `make invariants`)
```

- `domain/` holds pure logic: types, state transitions, ledger-entry builders. It is unit tested,
  with no I/O.
- `app/` holds use cases. It opens the transaction (`platform.TxRunner`) and calls `store/` and
  other modules' exported APIs.
- `store/` holds the generated sqlc code plus thin adapters. It is the only place SQL runs.

## Core types (`internal/money`)

```go
type Currency string            // ISO 4217
const CurrencyMXN Currency = "MXN"

type Money struct {
    Amount   int64    // minor units (centavos); never float
    Currency Currency
}

type Odds int64                 // decimal odds × OddsScale; 2.15 → 21500
const OddsScale Odds = 10_000

// Payout returns stake × odds / OddsScale, floored to the minor unit.
// Returns ErrOverflow if stake × odds does not fit in int64.
func Payout(stake Money, odds Odds) (Money, error)
```

Arithmetic on `Money` with different currencies returns `ErrCurrencyMismatch`.

## Accounts and ledger

Each `(user_id, currency)` has four sub-accounts. The house has entries-only accounts with no
balance row.

| Account | Kind | Meaning |
|---|---|---|
| `user_available` | user | Spendable |
| `user_reserved` | user | Stakes of `PENDING`/`OPEN` bets |
| `user_withdrawal_hold` | user | Withdrawals in flight |
| `user_debt` | user | Owed after a correction clawback ([ADR 0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md)) |
| `house_revenue` | house | Lost stakes |
| `house_payouts` | house | Winnings paid beyond the stake |
| `house_provider_clearing` | house | Money in or out through the payment provider |

### Ledger transaction kinds and entries

Each row is one ledger transaction. Its entries always sum to zero.

| Kind | Entries |
|---|---|
| `bet_reserve` | available −s, reserved +s |
| `bet_release` (rejected or void) | reserved −s, available +s |
| `bet_lose` | reserved −s, house_revenue +s |
| `bet_win` | reserved −s, house_payouts −(p−s), available +p |
| `reversal` | the exact negation of the referenced transaction; if `available` cannot cover its debit, the shortfall is a **negative** `user_debt` entry instead |
| `deposit` | house_provider_clearing −a, user_debt +r, available +(a − r), where r = min(a, debt owed) |
| `withdrawal_hold` | available −a, withdrawal_hold +a |
| `withdrawal_complete` | withdrawal_hold −a, house_provider_clearing +a |
| `withdrawal_fail` | withdrawal_hold −a, available +a |

`s` is the stake, `p` the payout from `money.Payout`, and `a` the amount.

**Debt repayment rule ([ADR 0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md)):** any ledger transaction that credits `user_available`
(`deposit`, `bet_win`, `bet_release`, `withdrawal_fail`) splits the credit while debt > 0:
`r = min(credit, debt owed)` goes as a positive `user_debt` entry, and the rest goes to `available`.
This is built once, in `wallet/domain`, and reused by every credit.

**Sign convention for `user_debt`:** a negative entry means the user owes more. The projection
column `account_balances.debt` stores the amount owed as a positive number, `debt = −Σ user_debt
entries`. Worked example: a win paid p = 250 is reversed while available = 100:
- the reversal entries are reserved +100, house_payouts +150, available −100, user_debt −150, and
  they sum to 0;
- a later deposit of 200 writes clearing −200, user_debt +150, available +50, and also sums to 0.

### Invariants (tested in every phase)

- **I-1** For every ledger transaction, Σ amount = 0 per currency.
- **I-2** For every `(user, currency)`: `account_balances.<sub>` = Σ entries of that sub-account
  (for `debt`: = −Σ entries).
- **I-3** `available, reserved, withdrawal_hold, debt ≥ 0` (CHECK constraints).
- **I-4** `reserved` = Σ stakes of the user's bets in `PENDING` or `OPEN`.
- **I-5** A bet is settled at most once per result version: `bet_settlements` primary key.
- **I-6** A provider deposit is credited at most once: `deposits` unique key.

## State machines

```text
Bet:        PENDING ──► OPEN ──► WON | LOST | VOID
               │                   │
               ▼                   ▼  (correction: reversal + resettle under version v+1)
            REJECTED             WON | LOST | VOID
Pre-match bets are created directly in OPEN. Only live bets pass through PENDING.

Withdrawal: RESERVED ──► SENT ──► COMPLETED
                       │ ├──► FAILED     (hold released)
                       │ └──► UNKNOWN ──► COMPLETED | FAILED   (provider status query or reconciliation)
```

Transitions are pure functions in `domain/`. An illegal transition returns `ErrInvalidTransition`.
`bets.status` is a projection: every transition also writes a ledger transaction and/or an outbox
event, so the bet's history can be rebuilt without it.

## Schema (PostgreSQL 16, abridged; the migrations are authoritative)

```sql
CREATE TABLE account_balances (           -- unpartitioned, ~3M rows per currency
  user_id uuid, currency char(3),
  available bigint NOT NULL DEFAULT 0 CHECK (available >= 0),
  reserved  bigint NOT NULL DEFAULT 0 CHECK (reserved  >= 0),
  withdrawal_hold bigint NOT NULL DEFAULT 0 CHECK (withdrawal_hold >= 0),
  debt      bigint NOT NULL DEFAULT 0 CHECK (debt      >= 0),
  version   bigint NOT NULL DEFAULT 0,     -- +1 per change; orders BalanceChanged events
  PRIMARY KEY (user_id, currency));

CREATE TABLE ledger_transactions (        -- PARTITION BY RANGE (created_at), monthly
  txn_id uuid, kind text, user_id uuid, currency char(3),
  reference_type text, reference_id uuid, reverses_txn_id uuid NULL,
  created_at timestamptz, PRIMARY KEY (txn_id, created_at));

CREATE TABLE ledger_entries (             -- PARTITION BY RANGE (created_at), monthly
  txn_id uuid, account text, user_id uuid NULL, currency char(3),
  amount bigint NOT NULL,                 -- signed
  created_at timestamptz);

CREATE TABLE bets (                       -- PARTITION BY RANGE (key_day), daily (ADR 0003)
  bet_id uuid, user_id uuid, idempotency_key uuid, key_day date,
  request_hash bytea, market_id uuid, selection_id uuid, mode text,   -- prematch | live
  currency char(3), stake bigint, odds bigint, payout bigint,
  status text, result_version int NULL, placed_at timestamptz, updated_at timestamptz,
  decide_by timestamptz NULL,                -- live PENDING only: settlement rejects past it
  PRIMARY KEY (bet_id, key_day),
  UNIQUE (user_id, idempotency_key, key_day));
-- per partition: CREATE INDEX ... ON bets (market_id) WHERE status IN ('PENDING','OPEN');

CREATE TABLE bet_settlements (            -- same partitioning as bets (by the bet's key_day)
  bet_id uuid, key_day date, result_version int, kind text,  -- settle | reverse
  txn_id uuid, created_at timestamptz,
  PRIMARY KEY (bet_id, key_day, result_version, kind));

CREATE TABLE market_results (market_id uuid, version int, outcome jsonb, received_at timestamptz,
  PRIMARY KEY (market_id, version));
CREATE TABLE settlement_jobs (market_id uuid, result_version int, status text, created_at timestamptz,
  PRIMARY KEY (market_id, result_version));
CREATE TABLE settlement_failures (bet_id uuid, key_day date, market_id uuid, result_version int,
  error text, attempts int, created_at timestamptz, resolved_at timestamptz NULL,
  PRIMARY KEY (bet_id, key_day, result_version));

CREATE TABLE deposits (provider text, provider_tx_id text, user_id uuid, currency char(3),
  amount bigint, txn_id uuid, received_at timestamptz, PRIMARY KEY (provider, provider_tx_id));
CREATE TABLE withdrawals (withdrawal_id uuid PRIMARY KEY, user_id uuid, idempotency_key uuid,
  request_hash bytea, currency char(3), amount bigint, status text, provider_ref text NULL,
  created_at timestamptz, updated_at timestamptz, UNIQUE (user_id, idempotency_key));

CREATE TABLE outbox (                     -- PARTITION BY RANGE (created_at), hourly; dropped once published
  event_id uuid, partition_key text,
  user_seq bigint,                           -- the user's balance version written by the same tx
  event_type text, schema_version int,
  payload bytea, created_at timestamptz, published_at timestamptz NULL,
  PRIMARY KEY (event_id, created_at));

CREATE TABLE balance_snapshots (          -- written before a ledger month is archived
  user_id uuid, currency char(3), as_of_month date,
  available bigint, reserved bigint, withdrawal_hold bigint, debt bigint,
  archive_checksum text, created_at timestamptz,
  PRIMARY KEY (user_id, currency, as_of_month));
```

Why the partitioning is shaped like this:
- PostgreSQL unique constraints on a partitioned table must include the partition key. Every
  idempotency guard is therefore partitioned by a value that is fixed for its subject: the key's
  embedded day for `bets`, and the bet's `key_day` for `bet_settlements`.
- Tables whose guard must stay global and whose volume is small (`deposits`, `withdrawals`,
  `market_results`) are not partitioned.
