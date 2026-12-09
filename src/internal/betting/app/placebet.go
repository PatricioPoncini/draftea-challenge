package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"draftea/wallet/internal/betting/domain"
	"draftea/wallet/internal/betting/store"
	"draftea/wallet/internal/money"
	"draftea/wallet/internal/outbox"
	"draftea/wallet/internal/platform/clock"
	"draftea/wallet/internal/platform/ids"
	"draftea/wallet/internal/platform/postgres"
	walletapp "draftea/wallet/internal/wallet/app"
	walletdomain "draftea/wallet/internal/wallet/domain"
)

const (
	DefaultIdempotencyWindow        = 24 * time.Hour
	DefaultStatementTimeout         = 100 * time.Millisecond
	betPlacedSchemaVersion    int32 = 1
	sqlStateQueryCanceled           = "57014"
	beginWithStatementTimeout       = "BEGIN; SET LOCAL statement_timeout = %d"
)

type Options struct {
	IdempotencyWindow time.Duration
	StatementTimeout  time.Duration
}

type Result struct {
	Bet      domain.Bet
	Balance  walletdomain.Balance
	Replayed bool
}

type Placer struct {
	pool   *pgxpool.Pool
	wallet *walletapp.Wallet
	clock  clock.Clock
	opts   Options
}

func NewPlacer(pool *pgxpool.Pool, wallet *walletapp.Wallet, c clock.Clock, opts Options) *Placer {
	if opts.IdempotencyWindow == 0 {
		opts.IdempotencyWindow = DefaultIdempotencyWindow
	}
	if opts.StatementTimeout == 0 {
		opts.StatementTimeout = DefaultStatementTimeout
	}
	return &Placer{pool: pool, wallet: wallet, clock: c, opts: opts}
}

type betPlacedPayload struct {
	BetID       uuid.UUID      `json:"bet_id"`
	UserID      uuid.UUID      `json:"user_id"`
	MarketID    uuid.UUID      `json:"market_id"`
	SelectionID uuid.UUID      `json:"selection_id"`
	Stake       int64          `json:"stake_minor"`
	Payout      int64          `json:"payout_minor"`
	Currency    money.Currency `json:"currency"`
	Odds        money.Odds     `json:"odds_scaled"`
	Mode        domain.Mode    `json:"mode"`
	Status      domain.Status  `json:"status"`
}

// PlaceBet runs one transaction: bet insert, guarded reserve, ledger entries and outbox events.
// Idempotency lives in the unique index, not in a read-then-write check, so concurrent retries
// cannot both pass. A rejection rolls everything back, including the key, so a retry with the
// same key after a deposit is evaluated fresh (ADR 0003).
//
// The statement timeout bounds how long a bet may queue, mostly behind the same user's other
// transactions: a bot or high roller hammering one balance row gets ErrBusy (429) instead of
// holding connections and pushing everyone's latency up. It replaces a per-user rate limit at the
// edge. lock_timeout would not do: it limits each lock wait separately, and a queued UPDATE waits
// on several transactions in turn (measured: p99 stayed at ~500 ms with lock_timeout = 100 ms).
func (p *Placer) PlaceBet(ctx context.Context, cmd domain.PlaceBetCommand) (Result, error) {
	now := p.clock.Now()
	keyDay, err := domain.KeyDay(cmd.IdempotencyKey, now, p.opts.IdempotencyWindow)
	if err != nil {
		return Result{}, err
	}
	payout, err := money.Payout(cmd.Stake, cmd.Odds)
	if err != nil {
		return Result{}, fmt.Errorf("compute payout: %w", err)
	}
	betID, err := ids.New()
	if err != nil {
		return Result{}, err
	}
	hash := domain.RequestHash(cmd)
	bet := domain.Bet{
		ID: betID, UserID: cmd.UserID, IdempotencyKey: cmd.IdempotencyKey, KeyDay: keyDay,
		MarketID: cmd.MarketID, SelectionID: cmd.SelectionID, Mode: domain.ModePrematch,
		Stake: cmd.Stake, Odds: cmd.Odds, Payout: payout, Status: domain.StatusOpen, PlacedAt: now,
	}

	var result Result
	// The timeout travels with BEGIN, so it costs no extra round trip.
	begin := pgx.TxOptions{BeginQuery: fmt.Sprintf(beginWithStatementTimeout, p.opts.StatementTimeout.Milliseconds())}
	err = postgres.InTxWith(ctx, p.pool, begin, func(tx pgx.Tx) error {
		q := store.New(tx)
		_, err := q.InsertBet(ctx, store.InsertBetParams{
			BetID: bet.ID, UserID: bet.UserID, IdempotencyKey: bet.IdempotencyKey, KeyDay: keyDay,
			RequestHash: hash, MarketID: bet.MarketID, SelectionID: bet.SelectionID, Mode: string(bet.Mode),
			Currency: string(bet.Stake.Currency), Stake: bet.Stake.Amount, Odds: int64(bet.Odds),
			Payout: payout.Amount, Status: string(bet.Status), PlacedAt: now,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			result, err = p.replay(ctx, tx, q, cmd, keyDay, hash)
			return err
		}
		if err != nil {
			return fmt.Errorf("insert bet: %w", err)
		}
		balance, err := p.wallet.Reserve(ctx, tx, bet.UserID, bet.Stake, walletapp.Reference{Type: walletapp.ReferenceBet, ID: bet.ID})
		if err != nil {
			return fmt.Errorf("reserve stake for bet %s: %w", bet.ID, err)
		}
		if err := appendBetPlaced(ctx, tx, bet, balance.Version, now); err != nil {
			return err
		}
		result = Result{Bet: bet, Balance: balance}
		return nil
	})
	var pgErr *pgconn.PgError
	if ctx.Err() == nil && errors.As(err, &pgErr) && pgErr.Code == sqlStateQueryCanceled {
		return Result{}, fmt.Errorf("place bet for user %s: %w", cmd.UserID, domain.ErrBusy)
	}
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func (p *Placer) replay(ctx context.Context, tx pgx.Tx, q *store.Queries, cmd domain.PlaceBetCommand, keyDay time.Time, hash []byte) (Result, error) {
	row, err := q.GetBetByIdempotencyKey(ctx, store.GetBetByIdempotencyKeyParams{
		UserID: cmd.UserID, IdempotencyKey: cmd.IdempotencyKey, KeyDay: keyDay,
	})
	if err != nil {
		return Result{}, fmt.Errorf("load bet for replay: %w", err)
	}
	if !bytes.Equal(row.RequestHash, hash) {
		return Result{}, domain.ErrIdempotencyConflict
	}
	balance, err := p.wallet.Balance(ctx, tx, cmd.UserID, money.Currency(row.Currency))
	if err != nil {
		return Result{}, err
	}
	currency := money.Currency(row.Currency)
	return Result{
		Bet: domain.Bet{
			ID: row.BetID, UserID: row.UserID, IdempotencyKey: row.IdempotencyKey, KeyDay: row.KeyDay,
			MarketID: row.MarketID, SelectionID: row.SelectionID, Mode: domain.Mode(row.Mode),
			Stake: money.New(row.Stake, currency), Odds: money.Odds(row.Odds), Payout: money.New(row.Payout, currency),
			Status: domain.Status(row.Status), PlacedAt: row.PlacedAt,
		},
		Balance:  balance,
		Replayed: true,
	}, nil
}

func appendBetPlaced(ctx context.Context, tx pgx.Tx, bet domain.Bet, userSeq int64, now time.Time) error {
	payload, err := json.Marshal(betPlacedPayload{
		BetID: bet.ID, UserID: bet.UserID, MarketID: bet.MarketID, SelectionID: bet.SelectionID,
		Stake: bet.Stake.Amount, Payout: bet.Payout.Amount, Currency: bet.Stake.Currency,
		Odds: bet.Odds, Mode: bet.Mode, Status: bet.Status,
	})
	if err != nil {
		return fmt.Errorf("encode BetPlaced: %w", err)
	}
	eventID, err := ids.New()
	if err != nil {
		return err
	}
	return outbox.Append(ctx, tx, now, outbox.Event{
		ID: eventID, PartitionKey: bet.UserID.String(), UserSeq: userSeq,
		Type: outbox.EventBetPlaced, SchemaVersion: betPlacedSchemaVersion, Payload: payload,
	})
}
