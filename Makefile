.PHONY: check verify openapi evaluate bench test lint up down clean-env psql web

check:           ## Fast loop (~1 min): formatting, vet, Go tests, web lint/tests/build
	$(MAKE) lint test
	cd web && npm ci --silent && npm run lint && npm test && npm run build
	@if [ -n "$$TEST_DATABASE_URL" ]; then echo "check passed (with database tests)"; else echo "check passed (database tests skipped: set TEST_DATABASE_URL to include them)"; fi

verify:          ## Full loop (~8 min): fresh stack, Collector check, browser end-to-end test
	scripts/verify.sh

openapi:         ## Write docs/openapi.json again after a change to the API
	go test ./internal/httpapi -run TestSpecInDocsIsCurrent -update

evaluate:        ## Score incident reports against the demo scenarios' known causes (stack must be running)
	go run ./cmd/evaluate

bench:           ## Measure this machine's limits with a separate, temporary database
	benchmarks/run.sh

test:            ## Go tests with the race detector
	go test -race ./...

lint:            ## Formatting, vet, and golangci-lint if it is installed
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	go vet ./...
	@if command -v golangci-lint >/dev/null; then golangci-lint run ./...; else echo "golangci-lint is not installed, so only the automated checks run it (https://golangci-lint.run)"; fi

up:              ## Start the full local stack
	docker compose up --build

down:            ## Stop the stack (keeps the database volume)
	docker compose down

clean-env:       ## Stop the stack AND delete its volumes: a clean environment
	docker compose down --volumes

psql:            ## Open a SQL shell on the IncidentLens database
	docker compose exec postgres psql -U incidentlens -d incidentlens

web:             ## Type-check, lint and build the frontend
	cd web && npm ci && npm run lint && npm run build
