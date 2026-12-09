package app_test

import (
	"context"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"draftea/wallet/internal/money"
	"draftea/wallet/internal/platform/pgtest"
	"draftea/wallet/internal/wallet/store"
)

const (
	readBenchUsers       = 100_000
	readBenchBalance     = 1_000_000
	readBenchConnections = 160
	readBenchParallelism = 16
	readOnlyParam        = "default_transaction_read_only"
	readOnlyOn           = "on"
	millisecondsPerSec   = 1000
	p99                  = 0.99
)

// BenchmarkReplicaBalanceRead measures primary-key balance reads on a read-only connection, the
// access pattern a reader instance serves. Locally it runs against the same server as the writer.
func BenchmarkReplicaBalanceRead(b *testing.B) {
	db := pgtest.NewForBenchmark(b, readBenchConnections)
	users := make([]uuid.UUID, readBenchUsers)
	for i := range users {
		users[i] = uuid.New()
	}
	now := time.Now().UTC()
	db.EnsurePartitions(b, now, partitionDays)
	db.BulkSeed(b, users, readBenchBalance, now)

	cfg := db.App.Config()
	cfg.ConnConfig.RuntimeParams[readOnlyParam] = readOnlyOn
	reader, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer reader.Close()
	q := store.New(reader)

	var (
		mu        sync.Mutex
		latencies []time.Duration
		reads     atomic.Int64
	)
	b.SetParallelism(readBenchParallelism)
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
			t0 := time.Now()
			if _, err := q.GetBalance(context.Background(), store.GetBalanceParams{UserID: users[r.IntN(len(users))], Currency: string(money.CurrencyMXN)}); err != nil {
				b.Error(err)
				return
			}
			local = append(local, time.Since(t0))
			reads.Add(1)
		}
	})
	elapsed := time.Since(start)
	b.StopTimer()
	if len(latencies) == 0 {
		return
	}
	slices.Sort(latencies)
	b.ReportMetric(float64(reads.Load())/elapsed.Seconds(), "reads/s")
	b.ReportMetric(float64(latencies[int(p99*float64(len(latencies)-1))].Microseconds())/millisecondsPerSec, "p99_ms")
}
