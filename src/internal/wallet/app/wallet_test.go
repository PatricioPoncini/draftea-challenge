package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/clock"
	"draftea/wallet/internal/platform/pgtest"
	"draftea/wallet/internal/platform/postgres"
	"draftea/wallet/internal/wallet/app"
	"draftea/wallet/internal/wallet/domain"
)

const partitionDays = 2

func setup(t *testing.T) (*pgtest.DB, *app.Wallet) {
	t.Helper()
	now := time.Date(2026, 6, 11, 18, 0, 0, 0, time.UTC)
	db := pgtest.New(t, pgtest.DefaultPoolSize)
	db.EnsurePartitions(t, now, partitionDays)
	return db, app.New(clock.NewFixed(now))
}

func seed(t *testing.T, db *pgtest.DB, w *app.Wallet, userID uuid.UUID, amount int64) {
	t.Helper()
	err := postgres.InTx(context.Background(), db.App, func(tx pgx.Tx) error {
		_, err := w.SeedForTest(context.Background(), tx, userID, money.New(amount, money.CurrencyMXN))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func reserve(db *pgtest.DB, w *app.Wallet, userID uuid.UUID, amount int64) (domain.Balance, error) {
	var balance domain.Balance
	err := postgres.InTx(context.Background(), db.App, func(tx pgx.Tx) error {
		var err error
		balance, err = w.Reserve(context.Background(), tx, userID, money.New(amount, money.CurrencyMXN),
			app.Reference{Type: app.ReferenceBet, ID: uuid.New()})
		return err
	})
	return balance, err
}

func TestReserve(t *testing.T) {
	tests := []struct {
		name          string
		deposit       int64
		debt          int64
		stake         int64
		wantErr       error
		wantAvailable int64
		wantReserved  int64
	}{
		{name: "reserves the stake", deposit: 1000, stake: 300, wantAvailable: 700, wantReserved: 300},
		{name: "exact balance", deposit: 1000, stake: 1000, wantAvailable: 0, wantReserved: 1000},
		{name: "insufficient funds writes nothing (AC-9)", deposit: 1000, stake: 1001, wantErr: app.ErrInsufficientFunds, wantAvailable: 1000},
		{name: "debt blocks even with funds (AC-9b)", deposit: 1000, debt: 1, stake: 100, wantErr: app.ErrDebtOutstanding, wantAvailable: 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, w := setup(t)
			userID := uuid.New()
			seed(t, db, w, userID, tt.deposit)
			if tt.debt > 0 {
				if _, err := db.Owner.Exec(context.Background(), "UPDATE account_balances SET debt = $1 WHERE user_id = $2", tt.debt, userID); err != nil {
					t.Fatal(err)
				}
			}
			ledgerRowsBefore := db.Count(t, "ledger_entries")
			outboxRowsBefore := db.Count(t, "outbox")

			_, err := reserve(db, w, userID, tt.stake)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			balance := currentBalance(t, db, w, userID)
			if balance.Available != tt.wantAvailable || balance.Reserved != tt.wantReserved {
				t.Fatalf("balance = %+v, want available %d reserved %d", balance, tt.wantAvailable, tt.wantReserved)
			}
			if tt.wantErr != nil {
				if db.Count(t, "ledger_entries") != ledgerRowsBefore || db.Count(t, "outbox") != outboxRowsBefore {
					t.Fatal("a rejected reserve wrote ledger or outbox rows")
				}
				return
			}
			db.AssertLedgerInvariants(t)
		})
	}
}

func TestReserveUnknownAccount(t *testing.T) {
	db, w := setup(t)
	if _, err := reserve(db, w, uuid.New(), 1); !errors.Is(err, app.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrAccountNotFound", err)
	}
}

func currentBalance(t *testing.T, db *pgtest.DB, w *app.Wallet, userID uuid.UUID) domain.Balance {
	t.Helper()
	var balance domain.Balance
	err := postgres.InTx(context.Background(), db.App, func(tx pgx.Tx) error {
		var err error
		balance, err = w.Balance(context.Background(), tx, userID, money.CurrencyMXN)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return balance
}
