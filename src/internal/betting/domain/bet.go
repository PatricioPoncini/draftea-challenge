package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/ids"
)

type Status string

const StatusOpen Status = "OPEN"

type Mode string

const ModePrematch Mode = "prematch"

var (
	ErrInvalidIdempotencyKey = errors.New("idempotency key must be a UUIDv7 within the accepted time window")
	ErrIdempotencyConflict   = errors.New("idempotency key reused with a different request")
	ErrBusy                  = errors.New("the bet could not be decided in time; retry with the same key")
)

type PlaceBetCommand struct {
	UserID         uuid.UUID
	IdempotencyKey uuid.UUID
	MarketID       uuid.UUID
	SelectionID    uuid.UUID
	Stake          money.Money
	Odds           money.Odds
}

type Bet struct {
	ID             uuid.UUID
	UserID         uuid.UUID
	IdempotencyKey uuid.UUID
	KeyDay         time.Time
	MarketID       uuid.UUID
	SelectionID    uuid.UUID
	Mode           Mode
	Stake          money.Money
	Odds           money.Odds
	Payout         money.Money
	Status         Status
	PlacedAt       time.Time
}

// KeyDay validates the client's idempotency key and returns the partition day it maps to.
// The day comes from the key itself, never from the server clock, so a retry that arrives after
// midnight still lands in the partition of the original attempt (ADR 0003). The window bounds
// how far a client clock may drift and how long a retry stays valid.
func KeyDay(key uuid.UUID, now time.Time, window time.Duration) (time.Time, error) {
	if !ids.IsV7(key) {
		return time.Time{}, fmt.Errorf("version %d: %w", key.Version(), ErrInvalidIdempotencyKey)
	}
	issuedAt := ids.TimeOf(key)
	if issuedAt.Before(now.Add(-window)) || issuedAt.After(now.Add(window)) {
		return time.Time{}, fmt.Errorf("issued at %s, now %s: %w", issuedAt.Format(time.RFC3339), now.Format(time.RFC3339), ErrInvalidIdempotencyKey)
	}
	y, m, d := issuedAt.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC), nil
}

// RequestHash fingerprints what the client asked for, so the same key with a different request
// is detected as a conflict instead of being replayed.
func RequestHash(cmd PlaceBetCommand) []byte {
	h := sha256.New()
	h.Write(cmd.UserID[:])
	h.Write(cmd.MarketID[:])
	h.Write(cmd.SelectionID[:])
	h.Write([]byte(cmd.Stake.Currency))
	_ = binary.Write(h, binary.BigEndian, cmd.Stake.Amount)
	_ = binary.Write(h, binary.BigEndian, int64(cmd.Odds))
	return h.Sum(nil)
}
