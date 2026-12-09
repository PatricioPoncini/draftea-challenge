package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"draftea/wallet/internal/platform/ids"
	"draftea/wallet/internal/platform/pgtest"
	"draftea/wallet/internal/platform/postgres"
)

const (
	sqlStateUniqueViolation       = "23505"
	sqlStateInsufficientPrivilege = "42501"
	partitionDays                 = 3
)

func TestMigrationsRollBackAndReapply(t *testing.T) {
	db := pgtest.New(t, pgtest.DefaultPoolSize)
	ctx := context.Background()
	if err := postgres.MigrateDownAll(ctx, db.Owner); err != nil {
		t.Fatalf("AC-5 down: %v", err)
	}
	if err := postgres.MigrateUp(ctx, db.Owner); err != nil {
		t.Fatalf("AC-5 up again: %v", err)
	}
	from := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	db.EnsurePartitions(t, from, partitionDays)
	db.EnsurePartitions(t, from, partitionDays)
}

// AC-6: the retry arrives after midnight, but the key still maps to the first attempt's partition,
// so the unique constraint sees both rows.
func TestDuplicateKeyAcrossMidnightHitsUniqueConstraint(t *testing.T) {
	db := pgtest.New(t, pgtest.DefaultPoolSize)
	ctx := context.Background()
	beforeMidnight := time.Date(2026, 3, 31, 23, 59, 59, 0, time.UTC)
	db.EnsurePartitions(t, beforeMidnight, partitionDays)

	key, err := ids.NewV7At(beforeMidnight)
	if err != nil {
		t.Fatal(err)
	}
	keyDay := ids.TimeOf(key).Truncate(24 * time.Hour)
	userID := uuid.New()
	insert := func(placedAt time.Time) error {
		_, err := db.App.Exec(ctx, `
			INSERT INTO bets (bet_id, user_id, idempotency_key, key_day, request_hash, market_id, selection_id,
			                  mode, currency, stake, odds, payout, status, placed_at, updated_at)
			VALUES ($1, $2, $3, $4, '\x00', $5, $6, 'prematch', 'MXN', 100, 20000, 200, 'OPEN', $7, $7)`,
			uuid.New(), userID, key, keyDay, uuid.New(), uuid.New(), placedAt)
		return err
	}
	if err := insert(beforeMidnight); err != nil {
		t.Fatal(err)
	}
	err = insert(beforeMidnight.Add(10 * time.Second))
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != sqlStateUniqueViolation {
		t.Fatalf("AC-6: second insert err = %v, want unique violation", err)
	}
}

func TestAppRoleCannotRewriteLedger(t *testing.T) {
	db := pgtest.New(t, pgtest.DefaultPoolSize)
	ctx := context.Background()
	statements := []string{
		"UPDATE ledger_entries SET amount = 0",
		"DELETE FROM ledger_entries",
		"UPDATE ledger_transactions SET kind = 'x'",
		"DELETE FROM ledger_transactions",
		"TRUNCATE ledger_entries",
	}
	for _, stmt := range statements {
		t.Run(stmt, func(t *testing.T) {
			_, err := db.App.Exec(ctx, stmt)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != sqlStateInsufficientPrivilege {
				t.Fatalf("AC-7: err = %v, want permission denied", err)
			}
		})
	}
}
