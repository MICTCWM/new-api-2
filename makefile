WEB_DIR = ./web
API_DIR = .
DEV_WEB_PORT ?= 5173
DEV_COMPOSE_FILE = docker-compose.dev.yml
DEV_POSTGRES_SERVICE = postgres
DEV_API_SERVICE = new-api
DEV_POSTGRES_DB = new-api
DEV_POSTGRES_USER = root
DEV_SQLITE_PATH ?= one-api.db

RUST_TOKEN_DIR := rust/token-estimator
RUST_TOKEN_LIB := target/release/libtoken_estimator.a
# Resolve the host inside the crate, only when a native recipe runs.
RUST_TOKEN_NATIVE = set -eu; cd $(RUST_TOKEN_DIR); \
	version=$$(rustc -vV); \
	host=$$(printf '%s\n' "$$version" | sed -nE 's/^host: ([[:alnum:]_]+-[[:alnum:]_.-]+-[[:alnum:]_.-]+)$$/\1/p'); \
	test -n "$$host"
# Go does not track external archives in its build cache. Key the cgo build on the release archive.
RUST_TOKEN_GO = set -eu; sum=$$(cksum < $(RUST_TOKEN_DIR)/$(RUST_TOKEN_LIB)); sum=$${sum%% *}; \
	case "$$sum" in ''|*[!0-9]*) exit 1 ;; esac; \
	flags=$$(go env CGO_CFLAGS); \
	GOWORK=off CGO_ENABLED=1 CGO_CFLAGS="$$flags -DRUST_TOKEN_CKSUM=$$sum" go

.PHONY: all build-web build-all-web start-api dev dev-api dev-api-rebuild dev-web reset-setup test
.PHONY: rust-token test-rust build-rust

all: build-all-web start-api

build-web:
	@echo "Building web frontend..."
	@cd $(WEB_DIR) && bun install --frozen-lockfile
	@cd $(WEB_DIR) && DISABLE_ESLINT_PLUGIN='true' VITE_REACT_APP_VERSION=$$(cat ../VERSION) bun run build

build-all-web: build-web

# Optional native BPE counter, token estimator and JSON scanners: Cargo (Rust 1.85+), Go and a C toolchain.
# The full binary also needs Bun.
# Publish only the explicit host build at the path cgo shares with plain cargo build --release.
rust-token:
	$(RUST_TOKEN_NATIVE); \
	cargo build --locked --release --target "$$host" --target-dir target; \
	src="target/$$host/release/$(notdir $(RUST_TOKEN_LIB))"; \
	test -f "$$src"; test -s "$$src"; \
	mkdir -p target/release; \
	tmp=$$(mktemp $(RUST_TOKEN_LIB).XXXXXX); \
	trap 'rm -f "$$tmp"' EXIT; \
	cp "$$src" "$$tmp"; mv -f "$$tmp" $(RUST_TOKEN_LIB)

test-rust: rust-token
	$(RUST_TOKEN_NATIVE); cargo test --locked --target "$$host" --target-dir target
	$(RUST_TOKEN_GO) test -tags rusttoken ./common ./service ./middleware ./relay/helper ./relay/channel/openai ./relay/channel/claude ./relay/channel/gemini

build-rust: rust-token build-web
	$(RUST_TOKEN_GO) build -tags rusttoken -ldflags "-s -w -X 'github.com/QuantumNous/new-api/common.Version=$$(cat VERSION)'" -o new-api .

start-api:
	@echo "Starting api dev server..."
	@cd $(API_DIR) && go run main.go &

dev-api:
	@echo "Starting api services (docker)..."
	@docker compose -f $(DEV_COMPOSE_FILE) up -d

dev-api-rebuild:
	@echo "Rebuilding and starting api service (docker)..."
	@docker compose -f $(DEV_COMPOSE_FILE) up -d --build $(DEV_API_SERVICE)

dev-web:
	@echo "Starting web frontend dev server..."
	@echo "Web frontend: http://localhost:$(DEV_WEB_PORT)"
	@cd $(WEB_DIR) && bun install
	@cd $(WEB_DIR) && bun run dev -- --host 0.0.0.0 --port $(DEV_WEB_PORT)

dev: dev-api dev-web

# The main package embeds the ignored web/dist output and is covered after build-web.
test:
	@echo "Testing root Go module..."
	@root_module=$$(GOWORK=off go list -m); \
		root_packages=$$(GOWORK=off go list -e ./... | grep -vxF "$$root_module"); \
		GOWORK=off go test $$root_packages
	@echo "Testing relaykit Go module..."
	@cd relaykit && GOWORK=off go test ./...

reset-setup:
	@echo "Resetting local setup wizard state..."
	@if docker compose -f $(DEV_COMPOSE_FILE) ps --services --status running | grep -qx "$(DEV_POSTGRES_SERVICE)"; then \
		echo "Detected running docker dev PostgreSQL. Removing setup record and root users..."; \
		docker compose -f $(DEV_COMPOSE_FILE) exec -T $(DEV_POSTGRES_SERVICE) \
			psql -U $(DEV_POSTGRES_USER) -d $(DEV_POSTGRES_DB) \
			-c 'DELETE FROM setups;' \
			-c 'DELETE FROM users WHERE role = 100;' \
			-c "DELETE FROM options WHERE key IN ('SelfUseModeEnabled', 'DemoSiteEnabled');"; \
		echo "Restarting docker dev api so setup status is recalculated..."; \
		docker compose -f $(DEV_COMPOSE_FILE) restart $(DEV_API_SERVICE); \
	elif db_path="$${SQLITE_PATH:-$(DEV_SQLITE_PATH)}"; db_path="$${db_path%%\?*}"; [ -f "$$db_path" ]; then \
		db_path="$${SQLITE_PATH:-$(DEV_SQLITE_PATH)}"; \
		db_path="$${db_path%%\?*}"; \
		echo "Detected local SQLite database: $$db_path"; \
		sqlite3 "$$db_path" \
			"DELETE FROM setups; DELETE FROM users WHERE role = 100; DELETE FROM options WHERE key IN ('SelfUseModeEnabled', 'DemoSiteEnabled');"; \
		echo "SQLite setup state reset. Restart the local api process before testing the setup wizard."; \
	else \
		echo "No running docker dev PostgreSQL or local SQLite database found."; \
		echo "Start the dev stack with 'make dev-api', or set SQLITE_PATH/DEV_SQLITE_PATH to your local SQLite database."; \
		exit 1; \
	fi
