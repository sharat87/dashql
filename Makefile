.DEFAULT_GOAL := dev

.PHONY: dev test build build-frontend lint vet fmt

dev: fmt build-frontend
	@bash scripts/serve.sh

fmt:
	@gofmt -w .
	@go vet ./...
	@pnpm exec biome format --write frontend || echo "biome not installed, run pnpm install"

test: vet build-frontend
	@if [ -f .env ]; then set -a; source .env; set +a; fi; go test ./...
	@pnpm test

build: build-frontend
	go build -o bin/server ./cmd/server

build-frontend:
	pnpm install --config.confirm-modules-purge=false
	node build.mjs

lint:
	@test -z "$$(gofmt -l .)" || (echo "Run gofmt on:" && gofmt -l . && exit 1)

vet: lint
	go vet ./...
