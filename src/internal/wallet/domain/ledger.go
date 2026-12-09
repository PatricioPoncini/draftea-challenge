package domain

import (
	"errors"
	"fmt"

	"draftea/wallet/internal/money"
)

type Account string

const (
	AccountUserAvailable         Account = "user_available"
	AccountUserReserved          Account = "user_reserved"
	AccountHouseProviderClearing Account = "house_provider_clearing"
)

type TxnKind string

const (
	KindBetReserve TxnKind = "bet_reserve"
	KindDeposit    TxnKind = "deposit"
)

type Entry struct {
	Account Account
	Amount  int64
}

type Transaction struct {
	Kind     TxnKind
	Currency money.Currency
	Entries  []Entry
}

type Balance struct {
	Currency       money.Currency
	Available      int64
	Reserved       int64
	WithdrawalHold int64
	Debt           int64
	Version        int64
}

var ErrUnbalanced = errors.New("ledger transaction does not sum to zero")

// Validate enforces invariant I-1: every ledger transaction sums to zero.
func (t Transaction) Validate() error {
	var sum int64
	for _, e := range t.Entries {
		sum += e.Amount
	}
	if sum != 0 {
		return fmt.Errorf("%s sums to %d: %w", t.Kind, sum, ErrUnbalanced)
	}
	return nil
}

func BuildReserve(stake money.Money) (Transaction, error) {
	if stake.Amount <= 0 {
		return Transaction{}, fmt.Errorf("reserve %d: %w", stake.Amount, money.ErrNonPositive)
	}
	return Transaction{
		Kind:     KindBetReserve,
		Currency: stake.Currency,
		Entries: []Entry{
			{Account: AccountUserAvailable, Amount: -stake.Amount},
			{Account: AccountUserReserved, Amount: stake.Amount},
		},
	}, nil
}

func BuildDeposit(amount money.Money) (Transaction, error) {
	if amount.Amount <= 0 {
		return Transaction{}, fmt.Errorf("deposit %d: %w", amount.Amount, money.ErrNonPositive)
	}
	return Transaction{
		Kind:     KindDeposit,
		Currency: amount.Currency,
		Entries: []Entry{
			{Account: AccountHouseProviderClearing, Amount: -amount.Amount},
			{Account: AccountUserAvailable, Amount: amount.Amount},
		},
	}, nil
}
