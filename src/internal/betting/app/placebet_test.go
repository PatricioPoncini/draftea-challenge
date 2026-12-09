package app_test

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"draftea/wallet/internal/betting/app"
	"draftea/wallet/internal/betting/domain"
	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/clock"
	"draftea/wallet/internal/platform/ids"
	"draftea/wallet/internal/platform/pgtest"
	"draftea/wallet/internal/platform/postgres"
	walletapp "draftea/wallet/internal/wallet/app"
)

const (
	partitionDays = 3
	odds          = money.Odds(25000)
	// The double-spend and retry-storm tests prove the guarded update and the unique index, so
	// they let every goroutine queue; TestHotUserFailsFastInsteadOfQueueing covers the timeout itself.
	queueingTimeout = 30 * time.Second
)

var testNow = time.Date(2026, 6, 11, 18, 0, 0, 0, time.UTC)

type fixture struct {
	db     *pgtest.DB
	clock  *clock.Fixed
	wallet *walletapp.Wallet
	placer *app.Placer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWith(t, app.Options{})
}

func newFixtureWith(t *testing.T, opts app.Options) *fixture {
	t.Helper()
	db := pgtest.New(t, pgtest.DefaultPoolSize)
	db.EnsurePartitions(t, testNow.Add(-24*time.Hour), partitionDays)
	c := clock.NewFixed(testNow)
	w := walletapp.New(c)
	return &fixture{db: db, clock: c, wallet: w, placer: app.NewPlacer(db.App, w, c, opts)}
}

func (f *fixture) deposit(t *testing.T, userID uuid.UUID, amount int64) {
	t.Helper()
	err := postgres.InTx(context.Background(), f.db.App, func(tx pgx.Tx) error {
		_, err := f.wallet.SeedForTest(context.Background(), tx, userID, money.New(amount, money.CurrencyMXN))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) command(t *testing.T, userID uuid.UUID, stake int64) domain.PlaceBetCommand {
	t.Helper()
	cmd, err := f.newCommand(userID, stake)
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}

func (f *fixture) newCommand(userID uuid.UUID, stake int64) (domain.PlaceBetCommand, error) {
	key, err := ids.NewV7At(f.clock.Now())
	if err != nil {
		return domain.PlaceBetCommand{}, err
	}
	return domain.PlaceBetCommand{
		UserID: userID, IdempotencyKey: key, MarketID: uuid.New(), SelectionID: uuid.New(),
		Stake: money.New(stake, money.CurrencyMXN), Odds: odds,
	}, nil
}

type tableCounts map[string]int

var countedTables = []string{"bets", "ledger_transactions", "ledger_entries", "outbox"}

func (f *fixture) counts(t *testing.T) tableCounts {
	t.Helper()
	c := tableCounts{}
	for _, table := range countedTables {
		c[table] = f.db.Count(t, table)
	}
	return c
}

func (c tableCounts) delta(after tableCounts) tableCounts {
	d := tableCounts{}
	for table, n := range after {
		d[table] = n - c[table]
	}
	return d
}

func TestPlaceBetHappyPath(t *testing.T) {
	f := newFixture(t)
	userID := uuid.New()
	f.deposit(t, userID, 10000)
	before := f.counts(t)

	res, err := f.placer.PlaceBet(context.Background(), f.command(t, userID, 3333))
	if err != nil {
		t.Fatal(err)
	}
	want := tableCounts{"bets": 1, "ledger_transactions": 1, "ledger_entries": 2, "outbox": 2}
	if got := before.delta(f.counts(t)); !maps.Equal(got, want) {
		t.Fatalf("AC-10: rows written %v, want %v", got, want)
	}
	if res.Balance.Available != 6667 || res.Balance.Reserved != 3333 {
		t.Fatalf("read-your-writes balance = %+v", res.Balance)
	}
	if res.Bet.Payout.Amount != 8332 || res.Bet.Status != domain.StatusOpen || res.Replayed {
		t.Fatalf("bet = %+v", res.Bet)
	}
	f.db.AssertInvariants(t)
}

func TestPlaceBetRejectedLeavesNoTraceAndKeyIsReusable(t *testing.T) {
	f := newFixture(t)
	userID := uuid.New()
	f.deposit(t, userID, 100)
	cmd := f.command(t, userID, 500)
	before := f.counts(t)

	if _, err := f.placer.PlaceBet(context.Background(), cmd); !errors.Is(err, walletapp.ErrInsufficientFunds) {
		t.Fatalf("err = %v, want ErrInsufficientFunds", err)
	}
	if d := before.delta(f.counts(t)); !maps.Equal(d, tableCounts{"bets": 0, "ledger_transactions": 0, "ledger_entries": 0, "outbox": 0}) {
		t.Fatalf("AC-11: a rejected bet wrote rows: %v", d)
	}

	f.deposit(t, userID, 400)
	res, err := f.placer.PlaceBet(context.Background(), cmd)
	if err != nil || res.Replayed {
		t.Fatalf("AC-11: retry after deposit: replayed=%v err=%v", res.Replayed, err)
	}
	f.db.AssertInvariants(t)
}

func TestPlaceBetSameKeyDifferentPayload(t *testing.T) {
	f := newFixture(t)
	userID := uuid.New()
	f.deposit(t, userID, 10000)
	cmd := f.command(t, userID, 100)
	if _, err := f.placer.PlaceBet(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	cmd.Stake.Amount = 200
	if _, err := f.placer.PlaceBet(context.Background(), cmd); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("AC-12: err = %v, want ErrIdempotencyConflict", err)
	}
	f.db.AssertInvariants(t)
}

func TestPlaceBetInvalidKeyRejectedBeforeAnyWrite(t *testing.T) {
	f := newFixture(t)
	userID := uuid.New()
	f.deposit(t, userID, 10000)
	stale, err := ids.NewV7At(testNow.Add(-app.DefaultIdempotencyWindow - time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]uuid.UUID{"v4": uuid.New(), "outside window": stale}
	before := f.counts(t)
	for name, key := range keys {
		t.Run(name, func(t *testing.T) {
			cmd := f.command(t, userID, 100)
			cmd.IdempotencyKey = key
			if _, err := f.placer.PlaceBet(context.Background(), cmd); !errors.Is(err, domain.ErrInvalidIdempotencyKey) {
				t.Fatalf("AC-13: err = %v", err)
			}
		})
	}
	if d := before.delta(f.counts(t)); d["bets"] != 0 || d["outbox"] != 0 {
		t.Fatalf("AC-13: rows written %v", d)
	}
}

func TestRetryAfterMidnightReplaysTheOriginalBet(t *testing.T) {
	f := newFixture(t)
	userID := uuid.New()
	f.deposit(t, userID, 10000)
	f.clock.Set(time.Date(2026, 6, 11, 23, 59, 59, 0, time.UTC))
	cmd := f.command(t, userID, 100)
	first, err := f.placer.PlaceBet(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}

	f.clock.Set(time.Date(2026, 6, 12, 0, 0, 5, 0, time.UTC))
	retry, err := f.placer.PlaceBet(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if !retry.Replayed || retry.Bet.ID != first.Bet.ID {
		t.Fatalf("AC-6: retry after midnight placed a new bet: first %s retry %s", first.Bet.ID, retry.Bet.ID)
	}
	f.db.AssertInvariants(t)
}

// AC-14: the guarded update is the only thing standing between 50 concurrent bets and a
// negative balance. Exactly balance/stake of them may win.
func TestDoubleSpend(t *testing.T) {
	const (
		goroutines = 50
		balance    = 1000
		stake      = 100
	)
	f := newFixtureWith(t, app.Options{StatementTimeout: queueingTimeout})
	userID := uuid.New()
	f.deposit(t, userID, balance)

	var ok, insufficient atomic.Int32
	errs := make(chan error, goroutines)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range goroutines {
		cmd := f.command(t, userID, stake)
		wg.Go(func() {
			<-start
			_, err := f.placer.PlaceBet(context.Background(), cmd)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, walletapp.ErrInsufficientFunds):
				insufficient.Add(1)
			default:
				errs <- err
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if ok.Load() != balance/stake || insufficient.Load() != goroutines-balance/stake {
		t.Fatalf("succeeded %d, insufficient %d", ok.Load(), insufficient.Load())
	}
	f.db.AssertInvariants(t)
}

// AC-15: concurrent retries of one key must produce one bet and move the money once.
func TestRetryStorm(t *testing.T) {
	const goroutines = 20
	f := newFixtureWith(t, app.Options{StatementTimeout: queueingTimeout})
	userID := uuid.New()
	f.deposit(t, userID, 10000)
	cmd := f.command(t, userID, 100)

	betIDs := make(chan uuid.UUID, goroutines)
	errs := make(chan error, goroutines)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			<-start
			res, err := f.placer.PlaceBet(context.Background(), cmd)
			if err != nil {
				errs <- err
				return
			}
			betIDs <- res.Bet.ID
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	close(betIDs)
	for err := range errs {
		t.Error(err)
	}
	distinct := map[uuid.UUID]int{}
	for id := range betIDs {
		distinct[id]++
	}
	if len(distinct) != 1 || f.db.Count(t, "bets") != 1 || f.db.Count(t, "ledger_transactions") != 2 {
		t.Fatalf("bet ids %v, bets %d, ledger txns %d (1 deposit + 1 reserve)", distinct, f.db.Count(t, "bets"), f.db.Count(t, "ledger_transactions"))
	}
	f.db.AssertInvariants(t)
}

// AC-16: random concurrent bets and retries across many users, then a full reconciliation.
func TestMixedLoadKeepsInvariants(t *testing.T) {
	const (
		users        = 200
		workers      = 32
		duration     = 10 * time.Second
		deposit      = 20_000
		maxStake     = 500
		retryPercent = 20
		percent      = 100
	)
	f := newFixture(t)
	userIDs := make([]uuid.UUID, users)
	for i := range userIDs {
		userIDs[i] = uuid.New()
		f.deposit(t, userIDs[i], deposit)
	}

	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()
	var placed, replayed, rejected, busy atomic.Int64
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			var last domain.PlaceBetCommand
			for ctx.Err() == nil {
				cmd, err := f.newCommand(userIDs[rand.IntN(users)], 1+rand.Int64N(maxStake))
				if err != nil {
					errs <- err
					return
				}
				if last.UserID != uuid.Nil && rand.IntN(percent) < retryPercent {
					cmd = last
				}
				res, err := f.placer.PlaceBet(context.Background(), cmd)
				switch {
				case err == nil && res.Replayed:
					replayed.Add(1)
				case err == nil:
					placed.Add(1)
				case errors.Is(err, walletapp.ErrInsufficientFunds):
					rejected.Add(1)
				case errors.Is(err, domain.ErrBusy):
					busy.Add(1)
				default:
					errs <- err
					return
				}
				last = cmd
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	t.Logf("placed %d, replayed %d, rejected %d, busy %d", placed.Load(), replayed.Load(), rejected.Load(), busy.Load())
	if int64(f.db.Count(t, "bets")) != placed.Load() {
		t.Fatalf("bets %d, placements %d", f.db.Count(t, "bets"), placed.Load())
	}
	f.db.AssertInvariants(t)
	assertUserSequences(t, f.db)
}

// assertUserSequences checks the ordering contract consumers rely on: per user, the balance
// events carry 1..version with no gap and no duplicate, so sorting by user_seq rebuilds the order
// in which the balance row actually changed.
func assertUserSequences(t *testing.T, db *pgtest.DB) {
	t.Helper()
	var broken int
	err := db.Owner.QueryRow(context.Background(), `
		SELECT count(*) FROM account_balances b
		JOIN (
			SELECT partition_key, count(*) AS n, count(DISTINCT user_seq) AS distinct_seqs, max(user_seq) AS max_seq
			FROM outbox WHERE event_type = 'BalanceChanged' GROUP BY partition_key
		) o ON o.partition_key = b.user_id::text
		WHERE NOT (o.n = o.distinct_seqs AND o.n = o.max_seq AND o.max_seq = b.version)`).Scan(&broken)
	if err != nil {
		t.Fatal(err)
	}
	if broken > 0 {
		t.Fatalf("%d users have gaps, duplicates or a mismatch in user_seq", broken)
	}
}

// A hot user's bet must fail fast while another transaction holds the balance row, write nothing,
// and succeed on retry once the row is free.
func TestHotUserFailsFastInsteadOfQueueing(t *testing.T) {
	f := newFixture(t)
	userID := uuid.New()
	f.deposit(t, userID, 10000)
	cmd := f.command(t, userID, 100)
	ctx := context.Background()

	holder, err := f.db.App.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "SELECT 1 FROM account_balances WHERE user_id = $1 FOR UPDATE", userID); err != nil {
		t.Fatal(err)
	}
	before := f.counts(t)
	_, err = f.placer.PlaceBet(ctx, cmd)
	if rbErr := holder.Rollback(ctx); rbErr != nil {
		t.Fatal(rbErr)
	}
	if !errors.Is(err, domain.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if d := before.delta(f.counts(t)); d["bets"] != 0 || d["ledger_entries"] != 0 || d["outbox"] != 0 {
		t.Fatalf("a busy rejection wrote rows: %v", d)
	}
	if _, err := f.placer.PlaceBet(ctx, cmd); err != nil {
		t.Fatalf("retry after the row is free: %v", err)
	}
	f.db.AssertInvariants(t)
	assertUserSequences(t, f.db)
}
