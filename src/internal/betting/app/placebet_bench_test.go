package app_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"draftea/wallet/internal/betting/app"
	"draftea/wallet/internal/betting/domain"
	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/clock"
	"draftea/wallet/internal/platform/ids"
	"draftea/wallet/internal/platform/pgtest"
	walletapp "draftea/wallet/internal/wallet/app"
)

const (
	benchUsers          = 100_000
	benchSeedBalance    = 1_000_000_000_000
	benchStake          = 100
	hotUserTrafficPct   = 10
	percent             = 100
	steadyParallelism   = 8
	maxBenchConnections = 330
	partitionsAroundNow = 3
	millisecondsPerSec  = 1000
	p50, p95, p99       = 0.50, 0.95, 0.99
)

// burstParallelism multiplies GOMAXPROCS: RunParallel starts parallelism × GOMAXPROCS goroutines,
// each holding one connection while it places bets back to back.
var burstParallelism = []int{1, 4, 8, 16, 32}

type benchEnv struct {
	db     *pgtest.DB
	placer *app.Placer
	users  []uuid.UUID
}

func newBenchEnv(b *testing.B) *benchEnv {
	b.Helper()
	db := pgtest.NewForBenchmark(b, maxBenchConnections)
	now := time.Now().UTC()
	db.EnsurePartitions(b, now.Add(-24*time.Hour), partitionsAroundNow)
	users := make([]uuid.UUID, benchUsers)
	for i := range users {
		users[i] = uuid.New()
	}
	db.BulkSeed(b, users, benchSeedBalance, now)
	c := clock.System{}
	return &benchEnv{db: db, placer: app.NewPlacer(db.App, walletapp.New(c), c, app.Options{}), users: users}
}

type pickUser func(r *rand.Rand) (uuid.UUID, bool)

func (e *benchEnv) uniform(r *rand.Rand) (uuid.UUID, bool) {
	return e.users[r.IntN(len(e.users))], false
}

func (e *benchEnv) hotUser(r *rand.Rand) (uuid.UUID, bool) {
	if r.IntN(percent) < hotUserTrafficPct {
		return e.users[0], true
	}
	return e.users[1+r.IntN(len(e.users)-1)], false
}

func BenchmarkPlaceBet(b *testing.B) {
	env := newBenchEnv(b)
	b.Run("uniform", func(b *testing.B) { env.run(b, steadyParallelism, env.uniform) })
	b.Run("hot_user", func(b *testing.B) { env.run(b, steadyParallelism, env.hotUser) })
	for _, p := range burstParallelism {
		b.Run(fmt.Sprintf("burst/parallelism=%d", p), func(b *testing.B) { env.run(b, p, env.uniform) })
	}
}

func (e *benchEnv) run(b *testing.B, parallelism int, pick pickUser) {
	var (
		mu        sync.Mutex
		latencies []time.Duration
		placed    atomic.Int64
		hotPlaced atomic.Int64
		busy      atomic.Int64
	)
	rowsBefore := e.totalRows(b)
	b.SetParallelism(parallelism)
	b.ResetTimer()
	start := time.Now()
	b.RunParallel(func(pb *testing.PB) {
		r := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
		var local []time.Duration
		defer func() {
			mu.Lock()
			latencies = append(latencies, local...)
			mu.Unlock()
		}()
		for pb.Next() {
			userID, hot := pick(r)
			key, err := ids.New()
			if err != nil {
				b.Error(err)
				return
			}
			cmd := domain.PlaceBetCommand{
				UserID: userID, IdempotencyKey: key, MarketID: uuid.New(), SelectionID: uuid.New(),
				Stake: money.New(benchStake, money.CurrencyMXN), Odds: odds,
			}
			t0 := time.Now()
			_, err = e.placer.PlaceBet(context.Background(), cmd)
			if errors.Is(err, domain.ErrBusy) {
				busy.Add(1)
				continue
			}
			if err != nil {
				b.Error(err)
				return
			}
			local = append(local, time.Since(t0))
			placed.Add(1)
			if hot {
				hotPlaced.Add(1)
			}
		}
	})
	elapsed := time.Since(start)
	b.StopTimer()

	n := placed.Load()
	if n == 0 {
		return
	}
	slices.Sort(latencies)
	b.ReportMetric(float64(n)/elapsed.Seconds(), "placements/s")
	b.ReportMetric(quantileMillis(latencies, p50), "p50_ms")
	b.ReportMetric(quantileMillis(latencies, p95), "p95_ms")
	b.ReportMetric(quantileMillis(latencies, p99), "p99_ms")
	b.ReportMetric(float64(e.totalRows(b)-rowsBefore)/float64(n), "rows/placement")
	b.ReportMetric(float64(busy.Load())/float64(n+busy.Load())*percent, "busy_%")
	if hotPlaced.Load() > 0 {
		b.ReportMetric(float64(hotPlaced.Load())/elapsed.Seconds(), "hot_user_placements/s")
	}
}

// totalRows sums the rows the placement path writes: inserts into four tables plus one balance
// update per placement, tracked through the version column.
func (e *benchEnv) totalRows(b *testing.B) int64 {
	b.Helper()
	var n int64
	err := e.db.Owner.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM bets)
		     + (SELECT count(*) FROM ledger_transactions)
		     + (SELECT count(*) FROM ledger_entries)
		     + (SELECT count(*) FROM outbox)
		     + (SELECT coalesce(sum(version), 0) FROM account_balances)`).Scan(&n)
	if err != nil {
		b.Fatal(err)
	}
	return n
}

func quantileMillis(sorted []time.Duration, q float64) float64 {
	idx := int(q * float64(len(sorted)-1))
	return float64(sorted[idx].Microseconds()) / millisecondsPerSec
}
