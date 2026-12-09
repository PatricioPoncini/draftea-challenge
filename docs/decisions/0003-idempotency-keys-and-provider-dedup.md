# 0003. Idempotency: UUIDv7 client key on the bet row; permanent dedup for provider deposits

## Context

A placement can time out on the client and be retried. The payment provider sometimes sends the
same deposit confirmation more than once, with no stated time bound ([G5](../assumptions.md)). Money must never be
created or paid twice.

## Options considered

1. **Separate `idempotency_keys` table with a TTL.** Unpartitioned for global uniqueness, so
   cleanup is \~35M row deletes/day (bloat, vacuum).
2. **Key as a column of the business row**, `UNIQUE (user_id, idempotency_key)`. But `bets`
   (\~1B rows/month) must be time-partitioned, and a PostgreSQL unique index on a partitioned table
   must include the partition key: uniqueness would hold only *within* a partition, so a retry
   crossing a partition boundary would place the bet twice.
2b. **Key on the row, partition derived from the key.** The key is a UUIDv7, which embeds its
   creation time. `bets` is partitioned by the day of that time, so the same key always lands in the
   same partition and `UNIQUE (user_id, idempotency_key, key_day)` is global.
3. **Idempotency in Redis** (`SET NX`) before the transaction. It is fast, but a Redis failure or
   eviction lets a duplicate through, and it is not atomic with the money change.

For deposits: a TTL-based dedup, or a permanent `UNIQUE (provider, provider_tx_id)`.

## Decision

**Bets: option 2b. Withdrawals: option 2** (low volume, unpartitioned table, permanent unique).
- The client sends `Idempotency-Key` as a UUIDv7. The server rejects other versions and keys whose
  embedded time is outside a configured window around now. It stores the key with a
  `request_hash` (stake, selection, odds, currency).
- Insert and money movement happen in one transaction. A concurrent duplicate blocks on the
  unique index, then gets the violation and returns the stored outcome.
- Same key with a different `request_hash` returns `409 Conflict`.

**Only successful outcomes are stored.** A rejection (insufficient funds, price moved) writes
nothing. A retry with the same key after a deposit is therefore evaluated fresh, against the
balance and price at that moment. This is intended.

**Deposits:** permanent `UNIQUE (provider, provider_tx_id)` on the deposit row. A duplicate
confirmation is acknowledged to the provider and changes nothing.

## What we give up

- Clients must generate UUIDv7 keys with a sane clock; a skewed device clock gets its placement
  rejected and must regenerate the key. Keys are never reusable.
- Rejections are not replayable. A retry may succeed where the first attempt failed. Clients must
  not assume "same key, same answer" for rejections. This is documented in the API contract.
- The idempotency index lives in each daily partition and is archived with it.

## What would make us change our mind

- Clients rely on identical answers for rejected retries (for example a UI that double-submits and
  shows two different results). Then store rejections too, with a short TTL, outside the money
  transaction.
- The provider guarantees a bounded retry window and the deposit table must shrink. Unlikely to
  matter at our deposit volume.
