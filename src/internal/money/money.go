package money

import (
	"errors"
	"fmt"
	"math"
)

type Currency string

const CurrencyMXN Currency = "MXN"

type Money struct {
	Amount   int64
	Currency Currency
}

type Odds int64

// OddsScale fixes decimal odds as integers: 2.15 is stored as 21500.
const OddsScale Odds = 10_000

var (
	ErrCurrencyMismatch = errors.New("currency mismatch")
	ErrOverflow         = errors.New("amount overflow")
	ErrNonPositive      = errors.New("amount must be positive")
	ErrInvalidOdds      = errors.New("odds must be greater than 1.0")
)

func New(amount int64, currency Currency) Money {
	return Money{Amount: amount, Currency: currency}
}

func (m Money) Add(other Money) (Money, error) {
	if m.Currency != other.Currency {
		return Money{}, fmt.Errorf("add %s to %s: %w", other.Currency, m.Currency, ErrCurrencyMismatch)
	}
	if (other.Amount > 0 && m.Amount > math.MaxInt64-other.Amount) ||
		(other.Amount < 0 && m.Amount < math.MinInt64-other.Amount) {
		return Money{}, ErrOverflow
	}
	return Money{Amount: m.Amount + other.Amount, Currency: m.Currency}, nil
}

func (m Money) Sub(other Money) (Money, error) {
	if other.Amount == math.MinInt64 {
		return Money{}, ErrOverflow
	}
	return m.Add(Money{Amount: -other.Amount, Currency: other.Currency})
}

// Payout returns stake × odds / OddsScale, floored to the minor unit (assumption G12).
// The overflow check runs before multiplying, so the result never wraps.
func Payout(stake Money, odds Odds) (Money, error) {
	if stake.Amount <= 0 {
		return Money{}, ErrNonPositive
	}
	if odds <= OddsScale {
		return Money{}, ErrInvalidOdds
	}
	if stake.Amount > math.MaxInt64/int64(odds) {
		return Money{}, ErrOverflow
	}
	return Money{Amount: stake.Amount * int64(odds) / int64(OddsScale), Currency: stake.Currency}, nil
}
