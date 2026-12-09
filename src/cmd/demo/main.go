// Command demo runs the phase 0 scenarios against the local PostgreSQL from docker-compose.yml,
// so a reader can watch each guarantee hold and then inspect the rows it wrote
// (scripts/sql, `make inspect`). It is not an API: HTTP belongs to phase 1.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"draftea/wallet/internal/platform/postgres"
)

const (
	ownerURLEnv     = "DEMO_DATABASE_URL"
	defaultOwnerURL = "postgres://wallet_owner:wallet_owner@localhost:55432/wallet?sslmode=disable"
	demoDatabase    = "wallet_demo"
	appRole         = "wallet_app"
	appPassword     = "wallet_app"

	ownerPoolSize int32 = 4
	appPoolSize   int32 = 64

	// Partitions from yesterday to tomorrow: the midnight scenario writes into yesterday's.
	partitionLookback = 24 * time.Hour
	partitionDays     = 3

	commandTimeout = 2 * time.Minute

	cmdReset = "reset"
)

var errUsage = errors.New("usage")

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if !errors.Is(err, errUsage) {
			_, _ = fmt.Fprintf(os.Stderr, "\nFAIL  %v\n", err)
		}
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		printUsage(out)
		return errUsage
	}
	name, rest := args[0], args[1:]
	scenario, known := scenarios[name]
	if !known && name != cmdReset {
		printUsage(out)
		return fmt.Errorf("unknown command %q: %w", name, errUsage)
	}

	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	url := os.Getenv(ownerURLEnv)
	if url == "" {
		url = defaultOwnerURL
	}
	if name == cmdReset {
		if err := dropDemoDatabase(ctx, url); err != nil {
			return err
		}
	}
	app, err := prepare(ctx, url)
	if err != nil {
		return err
	}
	defer app.Close()
	if name == cmdReset {
		_, _ = fmt.Fprintf(out, "database %s recreated and migrated\n", demoDatabase)
		return nil
	}
	r := report{out: out}
	r.title(name, scenario.claim)
	return scenario.run(ctx, env{app: app, report: r}, rest)
}

func printUsage(out io.Writer) {
	names := make([]string, 0, len(scenarios))
	for name := range scenarios {
		names = append(names, name)
	}
	sort.Strings(names)
	_, _ = fmt.Fprintf(out, "usage: demo <command>\n\n  %-13s drop and recreate the %s database\n", cmdReset, demoDatabase)
	for _, name := range names {
		_, _ = fmt.Fprintf(out, "  %-13s %s\n", name, scenarios[name].usage)
	}
}

// prepare creates the demo database if it is missing, migrates it, makes sure today's partitions
// exist, and returns a pool connected as the application role, which has the same grants as
// production.
func prepare(ctx context.Context, url string) (*pgxpool.Pool, error) {
	admin, err := postgres.Connect(ctx, url, ownerPoolSize)
	if err != nil {
		return nil, fmt.Errorf("%w\nstart PostgreSQL with: make up", err)
	}
	defer admin.Close()
	var exists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", demoDatabase).Scan(&exists); err != nil {
		return nil, fmt.Errorf("look up database %s: %w", demoDatabase, err)
	}
	if !exists {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{demoDatabase}.Sanitize()); err != nil {
			return nil, fmt.Errorf("create database %s: %w", demoDatabase, err)
		}
	}

	owner, err := connect(ctx, url, "", "", ownerPoolSize)
	if err != nil {
		return nil, err
	}
	defer owner.Close()
	if err := postgres.MigrateUp(ctx, owner); err != nil {
		return nil, err
	}
	if err := postgres.EnsurePartitions(ctx, owner, time.Now().UTC().Add(-partitionLookback), partitionDays); err != nil {
		return nil, err
	}
	return connect(ctx, url, appRole, appPassword, appPoolSize)
}

func dropDemoDatabase(ctx context.Context, url string) error {
	admin, err := postgres.Connect(ctx, url, ownerPoolSize)
	if err != nil {
		return fmt.Errorf("%w\nstart PostgreSQL with: make up", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{demoDatabase}.Sanitize()+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop database %s: %w", demoDatabase, err)
	}
	return nil
}

func connect(ctx context.Context, url, user, password string, size int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.ConnConfig.Database = demoDatabase
	if user != "" {
		cfg.ConnConfig.User = user
		cfg.ConnConfig.Password = password
	}
	cfg.MaxConns = size
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to %s as %s: %w", demoDatabase, cfg.ConnConfig.User, err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping %s as %s: %w", demoDatabase, cfg.ConnConfig.User, err)
	}
	return pool, nil
}
