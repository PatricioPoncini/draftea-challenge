# 0004. Result corrections: reversal entries and a user debt sub-account

## Context

The results provider occasionally corrects a result it already sent, sometimes after winners were
paid and possibly after they withdrew the money. Records are immutable ([C2](../assumptions.md)). The balance check
`available >= 0` ([ADR 0002](0002-double-entry-ledger-with-balance-projection.md)) would reject a clawback that the user can no longer cover ([C3](../assumptions.md)).

## Options considered

1. **Allow negative `available`** for correction entries only. Simple, but a negative available
   balance leaks into every consumer and UI, and blurs "can this user bet?".
2. **Book the shortfall to a `debt` sub-account.** Withdrawals **and new bets** are blocked while `debt > 0`, and
   the next deposits repay debt first.
3. **House absorbs the loss** (`house:correction_loss`); no clawback. Simplest for users, but money
   leaves the house silently, and it is a business and regulatory call, not a technical one.

## Decision

Option 2.

**A correction is a resettlement, never an update.** For each bet settled under result version
`v`:
1. Write reversal entries that exactly negate the entries of version `v`, linked through
   `reverses_txn_id`.
2. Settle again under version `v+1` with new entries.

Both steps are one transaction per batch. They are idempotent by the `bet_settlements` primary
key `(bet_id, key_day, result_version, kind)`.

If reversing a win needs more than the user's `available`, the uncovered part moves
`debt +X` instead of `available −X`. The entries still sum to zero.

**Effects:**
- `debt > 0` blocks withdrawals **and new bets** until the debt is repaid. Bets already open still
  settle normally.
- **Every credit repays debt first:** deposits, wins, voids and releases. The credit is split
  into `r = min(credit, debt)` to `debt` and the rest to `available`, so the user unblocks without
  extra steps.
- A `UserDebtChanged` event lets risk and support act.

## What we give up

- One more sub-account and rule set in the wallet, plus a debt-repayment path on deposits.
- Users can see winnings disappear. Support and notifications must explain it, and that UX is
  outside our scope.
- Collecting debt may be restricted by regulation ([C3](../assumptions.md)). If so, write off the debt through an
  explicit `house:correction_loss` entry. That is a ledger change, not a redesign.

## What would make us change our mind

- Draftea or the regulator decides corrections after payout are absorbed by the house. Then use
  option 3, and the debt account disappears.
- Corrections after payout turn out to be very rare, and the support cost of debt exceeds the money
  recovered. Measure that before choosing.
