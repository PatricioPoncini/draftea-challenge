package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"draftea/wallet/internal/betting/app"
	"draftea/wallet/internal/betting/domain"
	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/clock"
	"draftea/wallet/internal/platform/ids"
	"draftea/wallet/internal/platform/postgres"
	walletapp "draftea/wallet/internal/wallet/app"
)

const (
	cmdBet         = "bet"
	cmdRetry       = "retry"
	cmdDoubleSpend = "double-spend"
	cmdHotUser     = "hot-user"
	cmdMidnight    = "midnight"

	defaultDeposit    = 100_00 // 100.00 MXN
	defaultStake      = 25_00  // 25.00 MXN
	demoOdds          = money.Odds(25_000)
	doubleSpendFunds  = 10_00 // 10.00 MXN
	doubleSpendStake  = 1_00  // 1.00 MXN
	doubleSpendRacers = 50

	// Double spend lets every racer queue on the balance row, as the test does: it demonstrates
	// the guarded update, not the timeout. hot-user demonstrates the timeout.
	queueingTimeout = 30 * time.Second
	// The retry in midnight arrives this long after midnight.
	afterMidnight = 5 * time.Second
)

var errUnexpected = errors.New("unexpected outcome")

type scenario struct {
	claim string
	usage string
	run   func(ctx context.Context, e env, args []string) error
}

var scenarios = map[string]scenario{
	cmdBet: {
		claim: "A bet is one transaction: bet, ledger, balance and events commit together.",
		usage: "place one bet (--stake centavos, --user to reuse a user)",
		run:   runBet,
	},
	cmdRetry: {
		claim: "A retry with the same key returns the stored bet and moves no money.",
		usage: "same key twice: same bet, one debit; other payload: conflict",
		run:   runRetry,
	},
	cmdDoubleSpend: {
		claim: "50 concurrent bets of 1.00 against a 10.00 balance: exactly 10 are accepted.",
		usage: "50 concurrent bets of 1.00 against 10.00: exactly 10 accepted",
		run:   runDoubleSpend,
	},
	cmdHotUser: {
		claim: "A bet stuck behind a held balance row fails fast instead of queueing.",
		usage: "held balance row: busy in ~100 ms, retry succeeds",
		run:   runHotUser,
	},
	cmdMidnight: {
		claim: "A key created before midnight and retried after it still finds its bet.",
		usage: "retry across midnight: same bet",
		run:   runMidnight,
	},
}

type env struct {
	app *pgxpool.Pool
	report
}

func (e env) placer(c clock.Clock, statementTimeout time.Duration) *app.Placer {
	return app.NewPlacer(e.app, walletapp.New(c), c, app.Options{StatementTimeout: statementTimeout})
}

// fundedUser opens an account with a balanced deposit transaction, as the tests do.
func (e env) fundedUser(ctx context.Context, c clock.Clock, amount int64) (uuid.UUID, error) {
	userID := uuid.New()
	err := postgres.InTx(ctx, e.app, func(tx pgx.Tx) error {
		_, err := walletapp.New(c).SeedForTest(ctx, tx, userID, money.New(amount, money.CurrencyMXN))
		return err
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("fund user: %w", err)
	}
	e.section("Setup")
	e.field("user", userID)
	e.field("deposit", mxn(amount))
	return userID, nil
}

// command builds what a client sends: a fresh UUIDv7 idempotency key created at the client's now.
func command(userID uuid.UUID, stake int64, now time.Time) (domain.PlaceBetCommand, error) {
	key, err := ids.NewV7At(now)
	if err != nil {
		return domain.PlaceBetCommand{}, err
	}
	return domain.PlaceBetCommand{
		UserID: userID, IdempotencyKey: key, MarketID: uuid.New(), SelectionID: uuid.New(),
		Stake: money.New(stake, money.CurrencyMXN), Odds: demoOdds,
	}, nil
}

// rejections maps the outcomes a client is told about to the status phase 1 gives them
// (specs/phase-1-placement-api.md). Zero means phase 1 defines no status for it.
var rejections = []struct {
	err    error
	status int
}{
	{walletapp.ErrInsufficientFunds, http.StatusPaymentRequired},
	{walletapp.ErrDebtOutstanding, http.StatusForbidden},
	{domain.ErrIdempotencyConflict, http.StatusConflict},
	{domain.ErrBusy, http.StatusTooManyRequests},
	{walletapp.ErrAccountNotFound, 0},
	{domain.ErrInvalidIdempotencyKey, 0},
}

func isBusinessRejection(err error) bool {
	for _, r := range rejections {
		if errors.Is(err, r.err) {
			return true
		}
	}
	return false
}

// describe names a rejection by its cause alone, without the wrapping context.
func describe(err error) string {
	for _, r := range rejections {
		if errors.Is(err, r.err) {
			if r.status == 0 {
				return r.err.Error()
			}
			return fmt.Sprintf("%s (HTTP %d in phase 1)", r.err, r.status)
		}
	}
	return err.Error()
}

func runBet(ctx context.Context, e env, args []string) error {
	flags := flag.NewFlagSet(cmdBet, flag.ContinueOnError)
	flags.SetOutput(e.out)
	userFlag := flags.String("user", "", "existing user id; empty creates a user with 100.00 MXN")
	stake := flags.Int64("stake", defaultStake, "stake in centavos (2500 = 25.00 MXN)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	c := clock.System{}
	var userID uuid.UUID
	var err error
	if *userFlag == "" {
		userID, err = e.fundedUser(ctx, c, defaultDeposit)
	} else {
		userID, err = uuid.Parse(*userFlag)
		e.section("Setup")
		e.field("user", fmt.Sprintf("%s (existing)", userID))
	}
	if err != nil {
		return err
	}
	cmd, err := command(userID, *stake, c.Now())
	if err != nil {
		return err
	}
	result, err := e.placer(c, app.DefaultStatementTimeout).PlaceBet(ctx, cmd)
	e.section(fmt.Sprintf("Place a bet of %s", mxn(*stake)))
	switch {
	case isBusinessRejection(err):
		e.rejected(err)
		e.pass("the rejection rolled back the whole transaction")
	case err != nil:
		return err
	default:
		e.bet(result)
		e.field("written", "1 bet, 1 ledger transaction, 2 entries, 1 balance update, 2 events")
		e.pass("all of it in one commit")
	}
	e.inspect(userID)
	return nil
}

func runRetry(ctx context.Context, e env, _ []string) error {
	c := clock.System{}
	userID, err := e.fundedUser(ctx, c, defaultDeposit)
	if err != nil {
		return err
	}
	placer := e.placer(c, app.DefaultStatementTimeout)
	cmd, err := command(userID, defaultStake, c.Now())
	if err != nil {
		return err
	}
	e.field("idempotency key", cmd.IdempotencyKey)

	first, err := placer.PlaceBet(ctx, cmd)
	if err != nil {
		return err
	}
	e.section("1. First request")
	e.bet(first)

	retry, err := placer.PlaceBet(ctx, cmd)
	if err != nil {
		return err
	}
	e.section("2. Retry: same key, same payload (the response was lost)")
	e.bet(retry)
	if !retry.Replayed || retry.Bet.ID != first.Bet.ID || retry.Balance.Available != first.Balance.Available {
		return fmt.Errorf("%w: the retry placed a second bet or moved money again", errUnexpected)
	}

	changed := cmd
	changed.Stake = money.New(defaultStake*2, money.CurrencyMXN)
	_, err = placer.PlaceBet(ctx, changed)
	if !errors.Is(err, domain.ErrIdempotencyConflict) {
		return fmt.Errorf("%w: same key with a different stake returned %v", errUnexpected, err)
	}
	e.section(fmt.Sprintf("3. Same key, different payload (stake %s)", mxn(changed.Stake.Amount)))
	e.rejected(err)

	e.pass("one bet and one debit for the key; a reused key with another payload is refused")
	e.inspect(userID)
	return nil
}

func runDoubleSpend(ctx context.Context, e env, _ []string) error {
	c := clock.System{}
	userID, err := e.fundedUser(ctx, c, doubleSpendFunds)
	if err != nil {
		return err
	}
	placer := e.placer(c, queueingTimeout)

	var (
		start              = make(chan struct{})
		wg                 sync.WaitGroup
		mu                 sync.Mutex
		accepted, rejected int
		failures           []error
	)
	for range doubleSpendRacers {
		cmd, err := command(userID, doubleSpendStake, c.Now())
		if err != nil {
			return err
		}
		wg.Go(func() {
			<-start
			_, err := placer.PlaceBet(ctx, cmd)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				accepted++
			case errors.Is(err, walletapp.ErrInsufficientFunds):
				rejected++
			default:
				failures = append(failures, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if len(failures) > 0 {
		return errors.Join(failures...)
	}

	balance, err := currentBalance(ctx, e.app, userID)
	if err != nil {
		return err
	}
	e.section(fmt.Sprintf("%d bets of %s released at the same instant", doubleSpendRacers, mxn(doubleSpendStake)))
	e.field("accepted", accepted)
	e.field("insufficient funds", rejected)
	e.section("Final balance")
	e.balance(balance.Available, balance.Reserved, balance.Version)
	if accepted != doubleSpendFunds/doubleSpendStake || balance.Available != 0 || balance.Reserved != doubleSpendFunds {
		return fmt.Errorf("%w: money was spent twice or lost", errUnexpected)
	}
	e.pass("the guarded UPDATE serialized the bets on the balance row: no overdraft")
	e.inspect(userID)
	return nil
}

func runHotUser(ctx context.Context, e env, _ []string) error {
	c := clock.System{}
	userID, err := e.fundedUser(ctx, c, defaultDeposit)
	if err != nil {
		return err
	}
	placer := e.placer(c, app.DefaultStatementTimeout)
	cmd, err := command(userID, defaultStake, c.Now())
	if err != nil {
		return err
	}
	e.field("statement timeout", app.DefaultStatementTimeout)

	holder, err := e.app.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin holder: %w", err)
	}
	if _, err := holder.Exec(ctx, "SELECT 1 FROM account_balances WHERE user_id = $1 FOR UPDATE", userID); err != nil {
		return errors.Join(fmt.Errorf("lock balance row: %w", err), holder.Rollback(ctx))
	}
	started := time.Now()
	_, err = placer.PlaceBet(ctx, cmd)
	waited := time.Since(started)
	if rbErr := holder.Rollback(ctx); rbErr != nil {
		return fmt.Errorf("release balance row: %w", rbErr)
	}
	if !errors.Is(err, domain.ErrBusy) {
		return fmt.Errorf("%w: a bet on a held row returned %v", errUnexpected, err)
	}
	var bets int
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM bets WHERE user_id = $1", userID).Scan(&bets); err != nil {
		return fmt.Errorf("count bets: %w", err)
	}
	if bets != 0 {
		return fmt.Errorf("%w: a busy rejection wrote %d bets", errUnexpected, bets)
	}
	e.section("1. Bet while another transaction holds the balance row")
	e.field("answered after", fmt.Sprintf("%d ms", waited.Milliseconds()))
	e.rejected(err)

	result, err := placer.PlaceBet(ctx, cmd)
	if err != nil {
		return fmt.Errorf("%w: the retry after the row was released failed: %v", errUnexpected, err)
	}
	e.section("2. Row released, client retries with the same key")
	e.bet(result)

	e.pass("the hot user waits at most the timeout; other users never queue behind it")
	e.inspect(userID)
	return nil
}

func runMidnight(ctx context.Context, e env, _ []string) error {
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	c := clock.NewFixed(midnight.Add(-time.Second))
	userID, err := e.fundedUser(ctx, c, defaultDeposit)
	if err != nil {
		return err
	}
	placer := e.placer(c, app.DefaultStatementTimeout)
	cmd, err := command(userID, defaultStake, c.Now())
	if err != nil {
		return err
	}
	e.field("idempotency key", cmd.IdempotencyKey)

	first, err := placer.PlaceBet(ctx, cmd)
	if err != nil {
		return err
	}
	e.section(fmt.Sprintf("1. Request at %s", c.Now().Format(time.RFC3339)))
	e.bet(first)

	c.Set(midnight.Add(afterMidnight))
	retry, err := placer.PlaceBet(ctx, cmd)
	if err != nil {
		return err
	}
	e.section(fmt.Sprintf("2. Response lost, retry at %s", c.Now().Format(time.RFC3339)))
	e.bet(retry)
	if !retry.Replayed || retry.Bet.ID != first.Bet.ID {
		return fmt.Errorf("%w: the retry after midnight placed a second bet", errUnexpected)
	}
	e.pass("key_day comes from the key's own time, so the unique index still caught the retry")
	e.inspect(userID)
	return nil
}

type balanceRow struct{ Available, Reserved, Version int64 }

func currentBalance(ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) (balanceRow, error) {
	var b balanceRow
	err := pool.QueryRow(ctx, "SELECT available, reserved, version FROM account_balances WHERE user_id = $1 AND currency = $2",
		userID, money.CurrencyMXN).Scan(&b.Available, &b.Reserved, &b.Version)
	if err != nil {
		return b, fmt.Errorf("read balance: %w", err)
	}
	return b, nil
}
