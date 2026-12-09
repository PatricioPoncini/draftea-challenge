# 0008. Odds validation from an in-memory feed, equal-or-better policy, PENDING for live bets

## Context

The external odds service is the source of truth for prices, which change many times per second
during a match. Markets are suspended around key events, such as a goal. Live betting needs an
acceptance delay against users with faster feeds, but placement p99 must be < 400 ms (conflict
[C1](../assumptions.md)). The burst of 12,000 placements/s happens right after a goal, when prices move most.

## Options considered

**Where to validate the price**
- **A synchronous call to the odds service per bet.** It is always fresh, but 12k calls/s add
  their latency and availability to ours.
- **A shared Valkey cache fed by the odds feed.** One copy, but one network hop per bet, and
  placement depends on Valkey.
- **An in-memory cache per instance fed by the odds feed** ([G3](../assumptions.md)). Validating is a map lookup, with
  no network hop and no extra dependency.

**Price policy ([G2](../assumptions.md))**
- Exact match: safest, but rejects most live bets.
- **Equal or better for the user.**
- User-chosen tolerance.

**Live delay**
- **(a)** Hold the HTTP request for the delay. That breaks the 400 ms budget and ties up connections.
- **(b)** Return `PENDING` and confirm asynchronously.

## Decision

- **Cache:** an in-memory cache per instance, holding price, market status and `updated_at`. An
  instance is not ready (health check) until it has caught up with the feed. A price older than a
  configured staleness bound counts as unavailable, and the bet is rejected.
- **Price policy: equal or better.** The bet always stores the *server* price.
- **Pre-match:** validated and `ACCEPTED` synchronously.
- **Live:** in one transaction, the bet is created as `PENDING` and the stake moves
  `available → reserved`, and the response is returned under 400 ms. After the configured delay
  (per sport), a worker re-checks price and market status:
  - if they still pass, the bet becomes `ACCEPTED`;
  - otherwise it becomes `REJECTED`, and a reversal entry releases the funds.
  - The client learns the outcome through an event or by polling.
  - Each `PENDING` bet has a `decide_by` deadline. Past it, settlement rejects the bet itself, so
    a dead worker can never block a market's settlement.
- **Market suspended:** the bet is rejected immediately with `BetRejected` (best-effort, [ADR 0006](0006-transactional-outbox-to-kinesis.md)).

## What we give up

- Each instance consumes the full odds feed: more memory per instance and slower cold starts.
- `PENDING` changes the client contract ([C1](../assumptions.md)). The app must show "pending" and handle a later
  rejection.
- A stale-but-within-bound price can be accepted. The staleness bound is a risk parameter owned by
  trading.

## What would make us change our mind

- The odds feed is too large for per-instance memory, or cold start delays scaling during a match.
  Then use a shared cache.
- Trading requires exact-price acceptance, or per-market tolerances. The policy is a pure function
  and changes in one place.
- Product rejects `PENDING`. Then the 400 ms SLO cannot cover live bets with a delay, and must be
  redefined with Draftea.
