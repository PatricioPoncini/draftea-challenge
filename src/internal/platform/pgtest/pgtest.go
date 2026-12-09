package pgtest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"draftea/wallet/internal/platform/postgres"
)

const (
	OwnerURLEnv     = "TEST_DATABASE_URL"
	BenchURLEnv     = "BENCH_DATABASE_URL"
	defaultOwnerURL = "postgres://wallet_owner:wallet_owner@localhost:55432/wallet?sslmode=disable"
	appRole         = "wallet_app"
	appPassword     = "wallet_app"
	databasePrefix  = "wallet_test_"
	ownerPoolSize   = 4
	DefaultPoolSize = 64
	setupTimeout    = 30 * time.Second
)

type DB struct {
	Owner *pgxpool.Pool
	App   *pgxpool.Pool
}

func urlFrom(envs ...string) string {
	for _, env := range envs {
		if url := os.Getenv(env); url != "" {
			return url
		}
	}
	return defaultOwnerURL
}

// New creates an empty, migrated database for one test or benchmark and drops it afterwards.
// It fails instead of skipping when PostgreSQL is unreachable: an integration test that silently
// does not run proves nothing.
func New(tb testing.TB, appPoolSize int32) *DB {
	tb.Helper()
	return newAt(tb, urlFrom(OwnerURLEnv), appPoolSize)
}

// NewForBenchmark is New pointed at BENCH_DATABASE_URL, so the same benchmark runs unchanged
// against Aurora.
func NewForBenchmark(tb testing.TB, appPoolSize int32) *DB {
	tb.Helper()
	return newAt(tb, urlFrom(BenchURLEnv, OwnerURLEnv), appPoolSize)
}

func newAt(tb testing.TB, url string, appPoolSize int32) *DB {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()

	admin, err := postgres.Connect(ctx, url, ownerPoolSize)
	if err != nil {
		tb.Fatalf("PostgreSQL unreachable (%s / %s): %v\nstart it with: docker compose -f src/docker-compose.yml up -d --wait", OwnerURLEnv, BenchURLEnv, err)
	}
	name := databasePrefix + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		admin.Close()
		tb.Fatalf("create database: %v", err)
	}
	tb.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), setupTimeout)
		defer dropCancel()
		if _, err := admin.Exec(dropCtx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			tb.Errorf("drop database %s: %v", name, err)
		}
		admin.Close()
	})

	owner := connectAs(ctx, tb, url, name, "", "", ownerPoolSize)
	if err := postgres.MigrateUp(ctx, owner); err != nil {
		tb.Fatalf("migrate: %v", err)
	}
	app := connectAs(ctx, tb, url, name, appRole, appPassword, appPoolSize)
	return &DB{Owner: owner, App: app}
}

func connectAs(ctx context.Context, tb testing.TB, url, database, user, password string, size int32) *pgxpool.Pool {
	tb.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		tb.Fatalf("parse database url: %v", err)
	}
	cfg.ConnConfig.Database = database
	if user != "" {
		cfg.ConnConfig.User = user
		cfg.ConnConfig.Password = password
	}
	cfg.MaxConns = size
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		tb.Fatalf("connect to %s as %s: %v", database, cfg.ConnConfig.User, err)
	}
	tb.Cleanup(pool.Close)
	return pool
}

func (db *DB) EnsurePartitions(tb testing.TB, from time.Time, days int) {
	tb.Helper()
	if err := postgres.EnsurePartitions(context.Background(), db.Owner, from, days); err != nil {
		tb.Fatal(err)
	}
}

// BulkSeed funds many accounts in three statements. Each account gets a balanced deposit
// transaction, so the ledger invariants hold exactly as if SeedForTest had been called per user.
func (db *DB) BulkSeed(tb testing.TB, userIDs []uuid.UUID, amount int64, at time.Time) {
	tb.Helper()
	ctx := context.Background()
	txnIDs := make([]uuid.UUID, len(userIDs))
	for i := range txnIDs {
		txnIDs[i] = uuid.New()
	}
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO account_balances (user_id, currency, available, updated_at)
		  SELECT unnest($1::uuid[]), 'MXN', $2, $3`, []any{userIDs, amount, at}},
		{`INSERT INTO ledger_transactions (txn_id, kind, user_id, currency, reference_type, reference_id, created_at)
		  SELECT t, 'deposit', u, 'MXN', 'deposit', t, $3 FROM unnest($1::uuid[], $2::uuid[]) AS x(u, t)`, []any{userIDs, txnIDs, at}},
		{`INSERT INTO ledger_entries (txn_id, account, user_id, currency, amount, created_at)
		  SELECT t, a.account, u, 'MXN', a.sign * $3::bigint, $4
		  FROM unnest($1::uuid[], $2::uuid[]) AS x(u, t),
		       (VALUES ('house_provider_clearing', -1), ('user_available', 1)) AS a(account, sign)`, []any{userIDs, txnIDs, amount, at}},
	}
	for _, stmt := range statements {
		if _, err := db.Owner.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			tb.Fatalf("bulk seed: %v", err)
		}
	}
}

func (db *DB) Count(tb testing.TB, table string) int {
	tb.Helper()
	var n int
	if err := db.Owner.QueryRow(context.Background(), "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
		tb.Fatalf("count %s: %v", table, err)
	}
	return n
}

// Each query returns the rows that break one invariant of specs/01-domain-and-data.md.
var ledgerInvariantViolations = map[string]string{
	"I-1 every ledger transaction sums to zero": `
		SELECT txn_id::text FROM ledger_entries GROUP BY txn_id, currency HAVING sum(amount) <> 0`,
	"I-2 the balance projection equals the sum of its ledger entries": `
		SELECT b.user_id::text FROM account_balances b
		LEFT JOIN (
			SELECT user_id, currency,
			       coalesce(sum(amount) FILTER (WHERE account = 'user_available'), 0)       AS available,
			       coalesce(sum(amount) FILTER (WHERE account = 'user_reserved'), 0)        AS reserved,
			       coalesce(sum(amount) FILTER (WHERE account = 'user_withdrawal_hold'), 0) AS withdrawal_hold,
			       -coalesce(sum(amount) FILTER (WHERE account = 'user_debt'), 0)           AS debt
			FROM ledger_entries GROUP BY user_id, currency
		) l USING (user_id, currency)
		WHERE (b.available, b.reserved, b.withdrawal_hold, b.debt)
		      IS DISTINCT FROM (l.available, l.reserved, l.withdrawal_hold, l.debt)`,
}

var betInvariantViolations = map[string]string{
	"I-4 reserved equals the stakes of the user's pending and open bets": `
		SELECT b.user_id::text FROM account_balances b
		LEFT JOIN (
			SELECT user_id, currency, sum(stake) AS stakes FROM bets
			WHERE status IN ('PENDING', 'OPEN') GROUP BY user_id, currency
		) s USING (user_id, currency)
		WHERE b.reserved <> coalesce(s.stakes, 0)`,
}

func (db *DB) AssertLedgerInvariants(tb testing.TB) {
	tb.Helper()
	db.assertNone(tb, ledgerInvariantViolations)
}

func (db *DB) AssertInvariants(tb testing.TB) {
	tb.Helper()
	db.assertNone(tb, ledgerInvariantViolations)
	db.assertNone(tb, betInvariantViolations)
}

func (db *DB) assertNone(tb testing.TB, violations map[string]string) {
	tb.Helper()
	for name, query := range violations {
		rows, err := db.Owner.Query(context.Background(), query)
		if err != nil {
			tb.Fatalf("%s: %v", name, err)
		}
		offenders, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			tb.Fatalf("%s: %v", name, err)
		}
		if len(offenders) > 0 {
			tb.Errorf("%s: violated by %d rows, first %s", name, len(offenders), offenders[0])
		}
	}
}
