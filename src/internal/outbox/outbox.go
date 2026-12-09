package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"draftea/wallet/internal/outbox/store"
)

type EventType string

const (
	EventBetPlaced      EventType = "BetPlaced"
	EventBalanceChanged EventType = "BalanceChanged"
)

type Event struct {
	ID            uuid.UUID
	PartitionKey  string
	UserSeq       int64
	Type          EventType
	SchemaVersion int32
	Payload       []byte
}

// Append writes events in the caller's transaction: they exist if and only if the money change
// that produced them commits (ADR 0006). UserSeq must be the user's balance version written by
// the same transaction; it is what orders one user's events downstream.
func Append(ctx context.Context, tx pgx.Tx, createdAt time.Time, events ...Event) error {
	params := store.AppendEventsParams{CreatedAt: createdAt}
	for _, e := range events {
		params.EventIds = append(params.EventIds, e.ID)
		params.PartitionKeys = append(params.PartitionKeys, e.PartitionKey)
		params.UserSeqs = append(params.UserSeqs, e.UserSeq)
		params.EventTypes = append(params.EventTypes, string(e.Type))
		params.SchemaVersions = append(params.SchemaVersions, e.SchemaVersion)
		params.Payloads = append(params.Payloads, e.Payload)
	}
	if err := store.New(tx).AppendEvents(ctx, params); err != nil {
		return fmt.Errorf("append %d outbox events: %w", len(events), err)
	}
	return nil
}
