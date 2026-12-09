package money

import (
	"errors"
	"math"
	"testing"
)

func TestPayout(t *testing.T) {
	tests := []struct {
		name    string
		stake   Money
		odds    Odds
		want    int64
		wantErr error
	}{
		{name: "floors to the centavo (AC-1)", stake: New(3333, CurrencyMXN), odds: 21500, want: 7165},
		{name: "exact", stake: New(10000, CurrencyMXN), odds: 25000, want: 25000},
		{name: "smallest stake floors down", stake: New(1, CurrencyMXN), odds: 19999, want: 1},
		{name: "largest stake that fits", stake: New(math.MaxInt64/25000, CurrencyMXN), odds: 25000, want: math.MaxInt64 / 25000 * 25000 / 10000},
		{name: "overflow is an error, never a wrap (AC-2)", stake: New(math.MaxInt64/25000+1, CurrencyMXN), odds: 25000, wantErr: ErrOverflow},
		{name: "zero stake", stake: New(0, CurrencyMXN), odds: 25000, wantErr: ErrNonPositive},
		{name: "negative stake", stake: New(-100, CurrencyMXN), odds: 25000, wantErr: ErrNonPositive},
		{name: "odds of 1.0 pay nothing", stake: New(100, CurrencyMXN), odds: 10000, wantErr: ErrInvalidOdds},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Payout(tt.stake, tt.odds)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && (got.Amount != tt.want || got.Currency != tt.stake.Currency) {
				t.Fatalf("got %+v, want %d %s", got, tt.want, tt.stake.Currency)
			}
		})
	}
}

func TestAddSub(t *testing.T) {
	const otherCurrency Currency = "USD"
	tests := []struct {
		name    string
		op      func() (Money, error)
		want    int64
		wantErr error
	}{
		{name: "add", op: func() (Money, error) { return New(100, CurrencyMXN).Add(New(50, CurrencyMXN)) }, want: 150},
		{name: "sub", op: func() (Money, error) { return New(100, CurrencyMXN).Sub(New(150, CurrencyMXN)) }, want: -50},
		{name: "add across currencies (AC-3)", op: func() (Money, error) { return New(100, CurrencyMXN).Add(New(1, otherCurrency)) }, wantErr: ErrCurrencyMismatch},
		{name: "sub across currencies (AC-3)", op: func() (Money, error) { return New(100, CurrencyMXN).Sub(New(1, otherCurrency)) }, wantErr: ErrCurrencyMismatch},
		{name: "add overflow", op: func() (Money, error) { return New(math.MaxInt64, CurrencyMXN).Add(New(1, CurrencyMXN)) }, wantErr: ErrOverflow},
		{name: "sub underflow", op: func() (Money, error) { return New(math.MinInt64, CurrencyMXN).Sub(New(1, CurrencyMXN)) }, wantErr: ErrOverflow},
		{name: "sub of min int", op: func() (Money, error) { return New(0, CurrencyMXN).Sub(New(math.MinInt64, CurrencyMXN)) }, wantErr: ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.op()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && got.Amount != tt.want {
				t.Fatalf("got %d, want %d", got.Amount, tt.want)
			}
		})
	}
}
