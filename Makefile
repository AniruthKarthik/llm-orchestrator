.PHONY: help build build-backend build-ui test test-media lint run run-dev smoke clean docker-build docker-push docker-run migrate-up migrate-down

# Sensible defaults
IMAGE ?= llm-orchestrator
TAG   ?= latest
PORT  ?= 8080

help: ## Show this help message
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'
	@echo ""

# ─── Build ────────────────────────────────────────────────────────────────────

build: build-backend build-ui ## Build everything (backend + UI)

build-backend: ## Compile the Go server and CLI binaries
	CGO_ENABLED=0 go build -ldflags="-s -w" -o server ./cmd/server
	CGO_ENABLED=0 go build -ldflags="-s -w" -o orch ./cmd/orch

build-ui: ## Build the React UI (output: ui/dist)
	cd ui && npm ci && npm run build

# ─── Test ─────────────────────────────────────────────────────────────────────

test: ## Run all Go tests
	go test -race -count=1 ./cmd/... ./internal/...

test-media: ## Exercise PDF, OCR, and video tools with mandatory local prerequisites
	@for tool in pdftotext pdftoppm tesseract ffprobe ffmpeg; do command -v "$$tool" >/dev/null || { echo "$$tool is required" >&2; exit 1; }; done
	@tesseract --list-langs | grep -qx eng
	TEST_REQUIRE_MEDIA=1 go test -race -count=1 -run 'TestM03Documents|TestM03Video|TestPDFOCRUsesBoundedRasterSize|TestMediaProcessBounds' ./internal/executor

test-cover: ## Run tests and open coverage report
	go test -race -coverprofile=coverage.out ./cmd/... ./internal/... && go tool cover -html=coverage.out

lint: ## Run golangci-lint (install: https://golangci-lint.run/usage/install/)
	golangci-lint run ./...

# ─── Run ──────────────────────────────────────────────────────────────────────

run: build ## Build everything and start the server
	SERVER_PORT=:$(PORT) ./server

run-dev: build-backend ## Start the backend and Vite development server
	cd ui && npm ci
	@SERVER_PORT=:8080 ./server & backend=$$!; \
	trap 'kill "$$backend" 2>/dev/null || true; wait "$$backend" 2>/dev/null || true' EXIT; \
	cd ui && npm run dev

smoke: build-backend ## Verify startup, datastore selection and health endpoints
	bash scripts/smoke-server.sh

# ─── Docker ───────────────────────────────────────────────────────────────────

docker-build: ## Build the Docker image
	docker build -t $(IMAGE):$(TAG) .

docker-push: ## Push to a registry (set IMAGE and TAG)
	docker push $(IMAGE):$(TAG)

docker-run: ## Run the Docker image locally (requires .env)
	docker run --rm -p 127.0.0.1:$(PORT):8080 --env-file .env $(IMAGE):$(TAG)

# ─── Misc ─────────────────────────────────────────────────────────────────────

clean: ## Remove compiled binaries and UI build output
	rm -f server orch
	rm -rf ui/dist ui/dist-ssr

migrate-up: ## Apply all pending database migrations
	migrate -path=migrations -database "$(DATABASE_URL)" up

migrate-down: ## Roll back the last database migration
	migrate -path=migrations -database "$(DATABASE_URL)" down 1
