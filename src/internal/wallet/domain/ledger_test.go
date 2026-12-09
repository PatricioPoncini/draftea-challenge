package domain

import (
	"errors"
	"math"
	"testing"

	"draftea/wallet/internal/money"
)

func TestBuildReserveBalances(t *testing.T) {
	tests := []struct {
		name    string
		stake   int64
		wantErr error
	}{
		{name: "regular stake", stake: 10000},
		{name: "one centavo", stake: 1},
		{name: "max int64", stake: math.MaxInt64},
		{name: "zero", stake: 0, wantErr: money.ErrNonPositive},
		{name: "negative", stake: -1, wantErr: money.ErrNonPositive},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			txn, err := BuildReserve(money.New(tt.stake, money.CurrencyMXN))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if err := txn.Validate(); err != nil {
				t.Fatalf("AC-8: %v", err)
			}
			if got := amountOf(txn, AccountUserReserved); got != tt.stake {
				t.Fatalf("reserved %d, want %d", got, tt.stake)
			}
		})
	}
}

func TestBuildDeposit(t *testing.T) {
	txn, err := BuildDeposit(money.New(200, money.CurrencyMXN))
	if err != nil {
		t.Fatal(err)
	}
	if err := txn.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := amountOf(txn, AccountUserAvailable); got != 200 {
		t.Fatalf("available credit %d, want 200", got)
	}
	if _, err := BuildDeposit(money.New(0, money.CurrencyMXN)); !errors.Is(err, money.ErrNonPositive) {
		t.Fatalf("err = %v, want ErrNonPositive", err)
	}
}

func TestValidateRejectsUnbalanced(t *testing.T) {
	txn := Transaction{Kind: KindBetReserve, Entries: []Entry{{Account: AccountUserAvailable, Amount: -1}}}
	if err := txn.Validate(); !errors.Is(err, ErrUnbalanced) {
		t.Fatalf("err = %v, want ErrUnbalanced", err)
	}
}

func amountOf(txn Transaction, account Account) int64 {
	var sum int64
	for _, e := range txn.Entries {
		if e.Account == account {
			sum += e.Amount
		}
	}
	return sum
}
