# Local workflow for the phase 0 slice. Run `make help` from src/.
COMPOSE := docker compose -f docker-compose.yml
PSQL    := $(COMPOSE) exec -T postgres psql -U wallet_owner -d wallet_demo -v ON_ERROR_STOP=1
DEMO    := go run ./cmd/demo
# Demo targets start the database silently; `make up` shows the full output.
DB      := $(COMPOSE) up -d --wait >/dev/null 2>&1 || { echo "PostgreSQL did not start: run make up"; exit 1; }

.PHONY: help up down test bench lint demo-reset demo-bet demo-retry demo-double-spend \
        demo-hot-user demo-midnight demo-all inspect invariants psql

help: ## List the targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-18s %s\n", $$1, $$2}'

up: ## Start PostgreSQL 16 on localhost:55432
	@$(COMPOSE) up -d --wait

down: ## Stop PostgreSQL and delete its data
	@$(COMPOSE) down -v

test: up ## Unit and integration tests with the race detector
	go test ./... -race

lint: ## golangci-lint (forbidigo bans floats), in Docker
	@docker run --rm -v "$(CURDIR)":/app -w /app golangci/golangci-lint:latest golangci-lint run ./...

bench: up ## Benchmarks (see BENCHMARKS.md)
	go test -run '^$$' -bench . -benchtime 5s ./...

demo-reset: ## Recreate the wallet_demo database
	@$(DB)
	@$(DEMO) reset

demo-bet: ## Place one bet (STAKE=centavos, USER_ID=reuse a user)
	@$(DB)
	@$(DEMO) bet $(if $(USER_ID),--user $(USER_ID)) $(if $(STAKE),--stake $(STAKE))

demo-retry: ## Same key twice: one bet, one debit; other payload: conflict
	@$(DB)
	@$(DEMO) retry

demo-double-spend: ## 50 concurrent bets against a balance that covers 10
	@$(DB)
	@$(DEMO) double-spend

demo-hot-user: ## Held balance row: busy in ~100 ms, then the retry succeeds
	@$(DB)
	@$(DEMO) hot-user

demo-midnight: ## Retry across midnight still hits the original bet
	@$(DB)
	@$(DEMO) midnight

demo-all: demo-bet demo-retry demo-double-spend demo-hot-user demo-midnight invariants ## Every scenario, then the invariants

inspect: ## Balance, bets, ledger and events of USER_ID
	@test -n "$(USER_ID)" || (echo "usage: make inspect USER_ID=<uuid>"; exit 1)
	@$(PSQL) -v user_id=$(USER_ID) < scripts/sql/inspect-user.sql

invariants: ## I-1, I-2, I-4 and user_seq over the demo database (empty results = they hold)
	@$(PSQL) < scripts/sql/invariants.sql

psql: ## Interactive psql on the demo database
	@$(COMPOSE) exec postgres psql -U wallet_owner -d wallet_demo
