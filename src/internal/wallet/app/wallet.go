package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"draftea/wallet/internal/money"
	"draftea/wallet/internal/outbox"
	"draftea/wallet/internal/platform/clock"
	"draftea/wallet/internal/platform/ids"
	"draftea/wallet/internal/wallet/domain"
	"draftea/wallet/internal/wallet/store"
)

var (
	ErrInsufficientFunds = errors.New("insufficient funds")
	ErrDebtOutstanding   = errors.New("debt outstanding")
	ErrAccountNotFound   = errors.New("account not found")
)

type ReferenceType string

const (
	ReferenceBet     ReferenceType = "bet"
	ReferenceDeposit ReferenceType = "deposit"
)

type Reference struct {
	Type ReferenceType
	ID   uuid.UUID
}

const balanceChangedSchemaVersion int32 = 1

type balanceChangedPayload struct {
	UserID         uuid.UUID      `json:"user_id"`
	Currency       money.Currency `json:"currency"`
	Available      int64          `json:"available_minor"`
	Reserved       int64          `json:"reserved_minor"`
	WithdrawalHold int64          `json:"withdrawal_hold_minor"`
	Debt           int64          `json:"debt_minor"`
	BalanceVersion int64          `json:"balance_version"`
	CauseTxnID     uuid.UUID      `json:"cause_txn_id"`
}

type Wallet struct {
	clock clock.Clock
}

func New(c clock.Clock) *Wallet {
	return &Wallet{clock: c}
}

// Reserve moves a stake from available to reserved inside the caller's transaction (ADR 0002).
// The guarded update runs first: if it matches no row, nothing has been written yet and the
// caller's transaction rolls back clean. Ledger entries and the BalanceChanged event are written
// only after the balance row is locked and updated, so the three commit or vanish together.
func (w *Wallet) Reserve(ctx context.Context, tx pgx.Tx, userID uuid.UUID, stake money.Money, ref Reference) (domain.Balance, error) {
	txn, err := domain.BuildReserve(stake)
	if err != nil {
		return domain.Balance{}, err
	}
	now := w.clock.Now()
	q := store.New(tx)
	row, err := q.ReserveFunds(ctx, store.ReserveFundsParams{
		Amount: stake.Amount, Now: now, UserID: userID, Currency: string(stake.Currency),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Balance{}, w.whyReserveFailed(ctx, q, userID, stake.Currency)
	}
	if err != nil {
		return domain.Balance{}, fmt.Errorf("reserve funds: %w", err)
	}
	balance := toBalance(store.GetBalanceRow(row))
	if err := w.record(ctx, tx, userID, txn, ref, balance); err != nil {
		return domain.Balance{}, err
	}
	return balance, nil
}

func (w *Wallet) whyReserveFailed(ctx context.Context, q *store.Queries, userID uuid.UUID, currency money.Currency) error {
	row, err := q.GetBalance(ctx, store.GetBalanceParams{UserID: userID, Currency: string(currency)})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAccountNotFound
	}
	if err != nil {
		return fmt.Errorf("read balance after failed reserve: %w", err)
	}
	if row.Debt > 0 {
		return ErrDebtOutstanding
	}
	return ErrInsufficientFunds
}

func (w *Wallet) Balance(ctx context.Context, tx pgx.Tx, userID uuid.UUID, currency money.Currency) (domain.Balance, error) {
	row, err := store.New(tx).GetBalance(ctx, store.GetBalanceParams{UserID: userID, Currency: string(currency)})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Balance{}, ErrAccountNotFound
	}
	if err != nil {
		return domain.Balance{}, fmt.Errorf("get balance: %w", err)
	}
	return toBalance(row), nil
}

// SeedForTest credits a deposit without the payment-provider flow and without debt repayment,
// both out of scope for phase 0. Tests and benchmarks use it to fund accounts through balanced
// ledger transactions.
func (w *Wallet) SeedForTest(ctx context.Context, tx pgx.Tx, userID uuid.UUID, amount money.Money) (domain.Balance, error) {
	txn, err := domain.BuildDeposit(amount)
	if err != nil {
		return domain.Balance{}, err
	}
	now := w.clock.Now()
	q := store.New(tx)
	if err := q.OpenAccount(ctx, store.OpenAccountParams{UserID: userID, Currency: string(amount.Currency), Now: now}); err != nil {
		return domain.Balance{}, fmt.Errorf("open account: %w", err)
	}
	row, err := q.CreditAvailable(ctx, store.CreditAvailableParams{
		Amount: amount.Amount, Now: now, UserID: userID, Currency: string(amount.Currency),
	})
	if err != nil {
		return domain.Balance{}, fmt.Errorf("credit available: %w", err)
	}
	depositID, err := ids.New()
	if err != nil {
		return domain.Balance{}, err
	}
	balance := toBalance(store.GetBalanceRow(row))
	if err := w.record(ctx, tx, userID, txn, Reference{Type: ReferenceDeposit, ID: depositID}, balance); err != nil {
		return domain.Balance{}, err
	}
	return balance, nil
}

func (w *Wallet) record(ctx context.Context, tx pgx.Tx, userID uuid.UUID, txn domain.Transaction, ref Reference, balance domain.Balance) error {
	if err := txn.Validate(); err != nil {
		return err
	}
	txnID, err := ids.New()
	if err != nil {
		return err
	}
	now := w.clock.Now()
	params := store.InsertLedgerTransactionParams{
		TxnID: txnID, Kind: string(txn.Kind), UserID: userID, Currency: string(txn.Currency),
		ReferenceType: string(ref.Type), ReferenceID: ref.ID, CreatedAt: now,
	}
	for _, e := range txn.Entries {
		params.Accounts = append(params.Accounts, string(e.Account))
		params.Amounts = append(params.Amounts, e.Amount)
	}
	if err := store.New(tx).InsertLedgerTransaction(ctx, params); err != nil {
		return fmt.Errorf("insert ledger transaction %s: %w", txn.Kind, err)
	}
	payload, err := json.Marshal(balanceChangedPayload{
		UserID: userID, Currency: balance.Currency, Available: balance.Available, Reserved: balance.Reserved,
		WithdrawalHold: balance.WithdrawalHold, Debt: balance.Debt, BalanceVersion: balance.Version, CauseTxnID: txnID,
	})
	if err != nil {
		return fmt.Errorf("encode BalanceChanged: %w", err)
	}
	eventID, err := ids.New()
	if err != nil {
		return err
	}
	return outbox.Append(ctx, tx, now, outbox.Event{
		ID: eventID, PartitionKey: userID.String(), UserSeq: balance.Version,
		Type: outbox.EventBalanceChanged, SchemaVersion: balanceChangedSchemaVersion, Payload: payload,
	})
}

func toBalance(row store.GetBalanceRow) domain.Balance {
	return domain.Balance{
		Currency: money.Currency(row.Currency), Available: row.Available, Reserved: row.Reserved,
		WithdrawalHold: row.WithdrawalHold, Debt: row.Debt, Version: row.Version,
	}
}
