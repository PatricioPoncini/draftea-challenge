package domain

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/ids"
)

func TestKeyDay(t *testing.T) {
	const window = 24 * time.Hour
	now := time.Date(2026, 4, 1, 0, 0, 5, 0, time.UTC)
	mustV7 := func(at time.Time) uuid.UUID {
		id, err := ids.NewV7At(at)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	tests := []struct {
		name    string
		key     uuid.UUID
		wantDay time.Time
		wantErr error
	}{
		{name: "day comes from the key, not the clock", key: mustV7(time.Date(2026, 3, 31, 23, 59, 58, 0, time.UTC)), wantDay: time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)},
		{name: "same day", key: mustV7(now), wantDay: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{name: "v4 rejected (AC-13)", key: uuid.New(), wantErr: ErrInvalidIdempotencyKey},
		{name: "too old (AC-13)", key: mustV7(now.Add(-window - time.Second)), wantErr: ErrInvalidIdempotencyKey},
		{name: "from the future (AC-13)", key: mustV7(now.Add(window + time.Second)), wantErr: ErrInvalidIdempotencyKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := KeyDay(tt.key, now, window)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && !got.Equal(tt.wantDay) {
				t.Fatalf("day = %s, want %s", got, tt.wantDay)
			}
		})
	}
}

func TestRequestHashDetectsAnyChange(t *testing.T) {
	base := PlaceBetCommand{
		UserID: uuid.New(), IdempotencyKey: uuid.New(), MarketID: uuid.New(), SelectionID: uuid.New(),
		Stake: money.New(10000, money.CurrencyMXN), Odds: 25000,
	}
	variants := map[string]func(c *PlaceBetCommand){
		"stake":     func(c *PlaceBetCommand) { c.Stake.Amount++ },
		"odds":      func(c *PlaceBetCommand) { c.Odds++ },
		"selection": func(c *PlaceBetCommand) { c.SelectionID = uuid.New() },
		"market":    func(c *PlaceBetCommand) { c.MarketID = uuid.New() },
		"currency":  func(c *PlaceBetCommand) { c.Stake.Currency = "USD" },
	}
	for name, mutate := range variants {
		t.Run(name, func(t *testing.T) {
			changed := base
			mutate(&changed)
			if bytes.Equal(RequestHash(base), RequestHash(changed)) {
				t.Fatalf("hash did not change when %s changed", name)
			}
		})
	}
	sameKeyOtherKey := base
	sameKeyOtherKey.IdempotencyKey = uuid.New()
	if !bytes.Equal(RequestHash(base), RequestHash(sameKeyOtherKey)) {
		t.Fatal("hash must describe the request, not the key")
	}
}
