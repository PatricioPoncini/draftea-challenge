# Phase 4: deposits, withdrawals and debt

**Risk retired:** that a repeated provider confirmation credits twice, that a withdrawal whose
outcome is unknown pays twice or loses money, or that debt is bypassed.

**ADRs:** [0003](../docs/decisions/0003-idempotency-keys-and-provider-dedup.md), [0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md). **Depends on:** phases 0 and 3.

## Tasks

### P4-1 Deposit confirmation webhook

`POST /v1/provider/deposits` authenticates the provider through a signature, as the provider
integration specifies (out of scope). One transaction:
1. insert into `deposits`; `ON CONFLICT (provider, provider_tx_id)` means a duplicate, answer
   `200` and stop;
2. write a `deposit` ledger transaction: debt is repaid first ([`01-domain-and-data.md`](01-domain-and-data.md));
3. emit `DepositCredited` and `BalanceChanged`, plus `UserDebtChanged` if debt changed.

Acceptance:
- **AC-1** The same confirmation delivered 1, 2 and 50 times, concurrently and also days apart
  (clock injected), credits exactly once.
- **AC-2** A deposit of 200 with a debt of 150 leaves debt = 0 and available +50, and the entries
  sum to zero.

### P4-2 Withdrawal state machine

`POST /v1/withdrawals` takes an `Idempotency-Key` and refuses when `debt > 0`. One transaction:
the guarded hold `available → withdrawal_hold`, then the `withdrawals` row in `RESERVED`, then an
outbox row.

A worker sends the payout to the provider (a port with a fake adapter), always with
`withdrawal_id` as the provider's idempotency key, so a retried or replayed request can never pay
twice. Then it moves the withdrawal:

| Provider answer | New state | Ledger |
|---|---|---|
| OK | `COMPLETED` | `withdrawal_complete` |
| Definite failure | `FAILED` | `withdrawal_fail` (hold released) |
| Timeout or ambiguous error | `UNKNOWN` | none: the money stays held |

An `UNKNOWN` withdrawal is resolved **only** by the provider status query (polling with backoff)
or by reconciliation against the provider's report. It is never resolved by a timeout.

Acceptance:
- **AC-3** Concurrent withdrawals plus bets on the same balance never overdraw available (I-3).
- **AC-4** A provider timeout leaves the withdrawal `UNKNOWN` with the funds held. A status query
  answering "paid" completes it, and "not paid" fails it. No path releases the hold without a
  definite answer.
- **AC-5** A withdrawal request with `debt > 0` returns `409` with the `debt_outstanding` error and
  writes nothing.
- **AC-6** An `UNKNOWN` withdrawal older than the configured threshold raises an alert.

### P4-3 Debt rules

Acceptance:
- **AC-7** With debt > 0, a new bet is rejected with `debt_outstanding` and writes nothing. Bets
  already open still settle. After a deposit fully repays the debt, betting works again ([ADR 0004](../docs/decisions/0004-corrections-by-reversal-and-user-debt.md)).
- **AC-8** The `UserDebtChanged` event is emitted on every change of debt, both increase and
  repayment.
