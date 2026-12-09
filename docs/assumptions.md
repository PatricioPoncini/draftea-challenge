# Assumptions and brief gaps

## Conflicts

| # | Conflict | Assumption | Question for Draftea |
|---|---|---|---|
| C1 | Live bets need an acceptance delay (seconds), but placement p99 must be < 400 ms. | p99 measures time to a durable `OPEN` or `PENDING` (live, funds reserved); live confirmation is async. | Is `PENDING` acceptable? |
| C2 | Records are immutable, yet results get corrected after payout. | Reversal entries and resettlement; nothing is updated. | — |
| C3 | A correction can claw back winnings already withdrawn. | The shortfall becomes user debt; it blocks betting and withdrawals until credits repay it. | May we collect it? |

## Gaps

| # | Gap | Assumption | Question for Draftea |
|---|---|---|---|
| G1 | Result ordering. | Monotonic `version` per market. | Does the feed carry one? |
| G2 | Price changes. | Accept equal or better; store the server price. | Auto-accept better odds? |
| G3 | Odds delivery. | Push feed of prices and market status. | Is there one? |
| G4 | The 20 reads per bet. | Balance only. | Which screens? Is it polling? |
| G5 | Provider resend window. | Unbounded: permanent deposit dedup. | What window? |
| G6 | Withdrawal timeouts. | `UNKNOWN` until a status query or reconciliation. | Is there a status API? |
| G7 | Average load. | 400 bets/s, \~1B bets/month. | Real volume? |
| G8 | Second currency. | One currency per bet, no FX; accounts per `(user, currency)`. | Can a user hold both? |
| G9 | Rejected bets. | Not in the ledger; best-effort event. | Must they be audited? |
| G10 | 5-year storage. | 90 days in Aurora, then S3 Object Lock. | Acceptable to the regulator? |
| G11 | Settlement SLO clock. | Starts at first receipt of the result. | Is that the start? |
| G12 | Rounding, odds format. | Odds ×10⁴ integers; payout floored to the centavo. | Floor acceptable? |
| G13 | Client contract. | Identity arrives authenticated from Draftea's edge; UUIDv7 keys. | Can apps do UUIDv7? |
| G14 | Data residency. | Mexico Central; snapshot copies in a US region. New Relic telemetry (US) has no personal data. | May backups leave Mexico? Is New Relic already in use? |
| G15 | Greenfield or migration. | Greenfield. | Is there a wallet to migrate? |
| G16 | Business parameters. | Live delay 5 s (football), odds staleness 1 s, key window ±24 h, `UNKNOWN` alert 30 min. | What do trading and finance want? |
| G17 | "One page". | About 500 words. | What page size? |
| G18 | Long-lived bets (outrights). | They may stay open for months; their partitions stay in Aurora until settled. | Which markets, how long? |
| G19 | Regional disaster. | Restore from hourly snapshots (RPO \~1 h, RTO hours); later bets rebuilt from the event archive or voided and refunded. | Acceptable to Draftea and the regulator? |
