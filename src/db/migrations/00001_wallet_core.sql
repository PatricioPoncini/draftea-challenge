-- +goose Up
CREATE TABLE account_balances (
    user_id         uuid        NOT NULL,
    currency        char(3)     NOT NULL,
    available       bigint      NOT NULL DEFAULT 0 CHECK (available >= 0),
    reserved        bigint      NOT NULL DEFAULT 0 CHECK (reserved >= 0),
    withdrawal_hold bigint      NOT NULL DEFAULT 0 CHECK (withdrawal_hold >= 0),
    debt            bigint      NOT NULL DEFAULT 0 CHECK (debt >= 0),
    version         bigint      NOT NULL DEFAULT 0,
    updated_at      timestamptz NOT NULL,
    PRIMARY KEY (user_id, currency)
);

CREATE TABLE ledger_transactions (
    txn_id          uuid        NOT NULL,
    kind            text        NOT NULL,
    user_id         uuid        NOT NULL,
    currency        char(3)     NOT NULL,
    reference_type  text        NOT NULL,
    reference_id    uuid        NOT NULL,
    reverses_txn_id uuid,
    created_at      timestamptz NOT NULL,
    PRIMARY KEY (txn_id, created_at)
) PARTITION BY RANGE (created_at);

-- user_id is the user the transaction belongs to, also on house-account entries,
-- so a user's full money history is one index scan away.
CREATE TABLE ledger_entries (
    txn_id     uuid        NOT NULL,
    account    text        NOT NULL,
    user_id    uuid        NOT NULL,
    currency   char(3)     NOT NULL,
    amount     bigint      NOT NULL,
    created_at timestamptz NOT NULL
) PARTITION BY RANGE (created_at);

CREATE INDEX ledger_entries_user_idx ON ledger_entries (user_id, currency, account);

-- Partitioned by key_day, the UTC day embedded in the client's UUIDv7 idempotency key.
-- A unique index on a partitioned table must include the partition key, so the key is only
-- globally unique because the same key always maps to the same partition (ADR 0003).
CREATE TABLE bets (
    bet_id          uuid        NOT NULL,
    user_id         uuid        NOT NULL,
    idempotency_key uuid        NOT NULL,
    key_day         date        NOT NULL,
    request_hash    bytea       NOT NULL,
    market_id       uuid        NOT NULL,
    selection_id    uuid        NOT NULL,
    mode            text        NOT NULL,
    currency        char(3)     NOT NULL,
    stake           bigint      NOT NULL CHECK (stake > 0),
    odds            bigint      NOT NULL CHECK (odds > 0),
    payout          bigint      NOT NULL CHECK (payout > 0),
    status          text        NOT NULL,
    result_version  int,
    placed_at       timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    PRIMARY KEY (bet_id, key_day),
    UNIQUE (user_id, idempotency_key, key_day)
) PARTITION BY RANGE (key_day);

CREATE INDEX bets_open_by_market_idx ON bets (market_id) WHERE status IN ('PENDING', 'OPEN');

-- user_seq is the user's balance version after the transaction that wrote the event. It is
-- assigned under the balance-row lock, so it orders one user's events even when commits and
-- instance clocks disagree; created_at only drives partitioning.
CREATE TABLE outbox (
    event_id       uuid        NOT NULL,
    partition_key  text        NOT NULL,
    user_seq       bigint      NOT NULL,
    event_type     text        NOT NULL,
    schema_version int         NOT NULL,
    payload        bytea       NOT NULL,
    created_at     timestamptz NOT NULL,
    published_at   timestamptz,
    PRIMARY KEY (event_id, created_at)
) PARTITION BY RANGE (created_at);

CREATE INDEX outbox_unpublished_idx ON outbox (partition_key, user_seq, event_id) WHERE published_at IS NULL;

-- Creates the partitions for p_days days starting at p_from: daily for bets,
-- monthly for the ledger, hourly for the outbox. CREATE TABLE ... PARTITION OF takes an
-- ACCESS EXCLUSIVE lock on the parent, so in production this runs days ahead, off-peak,
-- never on the placement path. The advisory lock serializes concurrent callers.
-- +goose StatementBegin
CREATE FUNCTION ensure_partitions(p_from date, p_days int) RETURNS void
LANGUAGE plpgsql AS $$
DECLARE
    d       date;
    m       date;
    h       timestamptz;
    hr      int;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('ensure_partitions'));
    FOR i IN 0 .. p_days - 1 LOOP
        d := p_from + i;
        m := date_trunc('month', d)::date;

        EXECUTE format('CREATE TABLE IF NOT EXISTS %I PARTITION OF bets FOR VALUES FROM (%L) TO (%L)',
                       'bets_' || to_char(d, 'YYYYMMDD'), d, d + 1);
        EXECUTE format('CREATE TABLE IF NOT EXISTS %I PARTITION OF ledger_transactions FOR VALUES FROM (%L) TO (%L)',
                       'ledger_transactions_' || to_char(m, 'YYYYMM'),
                       m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC');
        EXECUTE format('CREATE TABLE IF NOT EXISTS %I PARTITION OF ledger_entries FOR VALUES FROM (%L) TO (%L)',
                       'ledger_entries_' || to_char(m, 'YYYYMM'),
                       m::timestamp AT TIME ZONE 'UTC', (m + interval '1 month')::timestamp AT TIME ZONE 'UTC');
        FOR hr IN 0 .. 23 LOOP
            h := d::timestamp AT TIME ZONE 'UTC' + make_interval(hours => hr);
            EXECUTE format('CREATE TABLE IF NOT EXISTS %I PARTITION OF outbox FOR VALUES FROM (%L) TO (%L)',
                           'outbox_' || to_char(h AT TIME ZONE 'UTC', 'YYYYMMDDHH24'), h, h + interval '1 hour');
        END LOOP;
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- Guardrail M-4: the application can append to the ledger but never change or remove it.
GRANT SELECT, INSERT, UPDATE ON account_balances TO wallet_app;
GRANT SELECT, INSERT ON ledger_transactions, ledger_entries TO wallet_app;
GRANT SELECT, INSERT, UPDATE ON bets, outbox TO wallet_app;

-- +goose Down
DROP FUNCTION ensure_partitions(date, int);
DROP TABLE outbox;
DROP TABLE bets;
DROP TABLE ledger_entries;
DROP TABLE ledger_transactions;
DROP TABLE account_balances;
