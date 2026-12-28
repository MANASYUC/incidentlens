# Contributing

Fixes, ideas and questions are welcome. For anything bigger than a fix, open an issue first, so that no work is wasted.

There is no licence file yet. Until there is one, the code may be read here but not reused, and by opening a pull request you agree that your change may be published under the licence the project picks.

## Set up

You need Go 1.26 or later, Node 22 or later, and Docker.

```sh
docker compose up --build    # dashboard on http://localhost:5173, demo shop included
make check                   # formatting, vet, Go tests, web lint, tests and build (about 1 minute)
```

The database tests need a PostgreSQL they may create databases in. Without one they are skipped, and `make check` says so.

```sh
docker run -d --name il-test -e POSTGRES_PASSWORD=test -p 5433:5432 postgres:17-alpine
export TEST_DATABASE_URL='postgres://postgres:test@localhost:5433/postgres?sslmode=disable'
make check
```

`make verify` runs what the automated checks run: a fresh stack, a Python app through a Collector, and the browser tests (about 8 minutes).

## Make a change

1. Branch from `main`.
2. Write a test that fails without your change. Detection and reports especially: a scene in `internal/investigate` or `internal/incidents` takes a few lines.
3. Keep the pull request to one subject, and say in it how you checked the change.
4. Add a line to `CHANGELOG.md` under *Unreleased* if somebody who runs or uses IncidentLens would notice.

| If you change | Also |
| --- | --- |
| A route or a field of the API | `make openapi`, and `docs/api.md` if it needs explaining |
| The database | Add a new numbered pair in `migrations/`. Never edit one that is merged |
| A setting | `.env.example`, both compose files and `docs/runbook.md` |
| How incidents are found or explained | `make evaluate` must still score 6 of 6 |
| A page of the dashboard | Look at it at 390 pixels wide, in light and in dark. Status is never shown by colour alone |
| A decision that someone may question later | A short record in `docs/decisions/` |

## Style

- Go: `gofmt`, `go vet` and `golangci-lint run` are clean. Errors are returned or logged, never dropped silently.
- Web: `npm run lint` is clean, and types come from `web/src/api/types.ts`.
- Comments say why, not what.
- Words in the dashboard and the docs are plain: say what happened and what to do.
- New dependencies need a reason. Much here is written by hand because the library would have been larger than the need.

Security problems do not go in a public issue: see [SECURITY.md](SECURITY.md).
