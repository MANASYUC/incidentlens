.PHONY: test lint up down clean-env psql web

test:            ## Go tests with the race detector
	go test -race ./...

lint:            ## Formatting and vet checks
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	go vet ./...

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
