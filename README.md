# links.andcake.dev

Snapshot & Comment: turn any public web page into a frozen copy that invited
people can comment on, Google Docs-style.

- Product requirements: [`docs/`](docs/)
- Implementation plan: [`plans/snapshot-and-comment.md`](plans/snapshot-and-comment.md)

## Requirements

- Go (version in `go.mod`)
- Node.js 26 and npm
- Docker with Compose
- [Task](https://taskfile.dev)
- [sqlc](https://sqlc.dev) and [golangci-lint](https://golangci-lint.run) v2

## Running

```sh
task up      # build and start the whole stack in Docker
task down    # stop it (task down -- --volumes also deletes its data)
```

The app is then at <http://localhost:8080> and caught email at
<http://localhost:8025>.

To work on the code, run the server and worker from source against the
dependencies in Docker:

```sh
task dev
```

If a default port is taken, override it: `SERVER_PORT`, `POSTGRES_PORT`,
`OBJECTSTORE_PORT`, `MAILPIT_UI_PORT`, `MAILPIT_SMTP_PORT`, `CHROME_PORT`. For example
`SERVER_PORT=18080 task up`.

## Testing

```sh
task lint              # golangci-lint and TypeScript type check
task test              # unit tests, no Docker needed
task test:integration  # adds tests that use Testcontainers (Postgres)
task test:e2e          # starts the stack and tests it over HTTP
task ci                # everything CI runs
```

## Layout

| Path | Contents |
| --- | --- |
| `cmd/server` | HTTP server: pages and API |
| `cmd/worker` | Background job runner |
| `cmd/migrate` | Applies database migrations and exits |
| `cmd/capture` | Command-line tool that freezes a page into a snapshot folder |
| `internal/store` | Connection pool, migrations, SQL queries and generated code (`dbgen`) |
| `internal/capture` | Page capture: browser control, cleaning, asset download |
| `internal/jobs` | Job definitions and queue clients |
| `internal/httpserver` | Routes and handlers |
| `internal/web` | Embedded templates and built frontend bundles |
| `web` | TypeScript sources |
| `e2e` | Tests that run against the Compose stack |

## Capturing a page by hand

```sh
task capture -- snap -o out https://example.com/post   # freeze a page into ./out
task capture -- verify out                             # check it is script-free and self-contained
```

The capture spike's findings are in
[`docs/spikes/capture-spike.md`](docs/spikes/capture-spike.md).

## Changing the database

Add a migration in `internal/store/migrations`, add or edit queries in
`internal/store/queries`, then run `task generate` and commit the result.
`task migrate` applies migrations to the database in `DATABASE_URL`.
