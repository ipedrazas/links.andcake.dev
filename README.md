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

The app is then at <http://localhost:8080>. Paste the address of a public
page to create a review. When the capture finishes you get a preview: accept
it, or capture again. Snapshots are served from a second origin,
<http://localhost:8081>, and caught email is at <http://localhost:8025>.

After changing code, run `task up` again to rebuild.

If a default port is taken, override it: `SERVER_PORT`, `SNAPSHOT_PORT`,
`POSTGRES_PORT`, `OBJECTSTORE_PORT`, `MAILPIT_UI_PORT`, `MAILPIT_SMTP_PORT`,
`CHROME_PORT`. For example `SERVER_PORT=18080 SNAPSHOT_PORT=18081 task up`.

There is no sign-in yet: every visitor acts as one of two stand-in users. Do
not put the server on the internet in this state.

## Commenting

On an accepted review, select text on the page and press **Comment**. The
thread appears beside the passage, which is highlighted. On a narrow screen
the threads are in a drawer opened with the **Comments** button.

Anyone can reply to a thread. People can edit and delete their own comments
only, and the server enforces that. Deleting erases what was written. A
deleted first comment leaves "This comment was deleted" in its place while
the thread has replies; a thread with no comments left is removed, with its
highlight.

The person who started a thread and the owner of the review can resolve it,
and reopen it. Resolved threads and their highlights are hidden; **Show
resolved** in the panel brings them back, greyed, with who resolved each and
when. A resolved thread takes no replies until it is reopened.

Until sign-in exists the review header offers a switch between two stand-in
users, Developer and Reviewer, so that "your own comments only" can be tried.

The page is in a sandboxed frame the app cannot see into. A small script
inside the frame (`web/src/agent.ts`) reports selections and where each
passage is, and the review screen (`web/src/comments.ts`) draws around it.
Finding a passage again is done by code from
[Hypothesis](https://github.com/hypothesis/client), kept in
`web/src/vendor/hypothesis` with its licence.

## How capture is contained

Capture loads pages chosen by strangers, so it is boxed in:

- **Chrome** runs on a Docker network with no route out. Its only exit is
  the `egress` proxy, which refuses any address that is not on the public
  internet (loopback, private ranges, link-local and cloud metadata
  addresses) and any port other than 80 and 443.
- **Snapshots** have scripts, event handlers, frames and forms removed
  before they are stored.
- **Viewing** happens on a separate origin, in a sandboxed frame, under a
  content security policy that allows only our own script. A snapshot
  cannot reach the app or its cookies.

## Testing

```sh
task lint              # golangci-lint and TypeScript type check
task test              # unit tests, no Docker needed
task test:integration  # adds tests that use Testcontainers (Postgres)
task test:e2e          # starts the stack with a fixture site and tests it, including in a browser
task ci                # everything CI runs
```

## Layout

| Path | Contents |
| --- | --- |
| `cmd/server` | HTTP server: pages and API |
| `cmd/worker` | Background job runner |
| `cmd/migrate` | Applies database migrations and exits |
| `cmd/egress` | Forward proxy that only connects to public addresses |
| `cmd/capture` | Command-line tool that freezes a page into a snapshot folder |
| `internal/store` | Connection pool, migrations, SQL queries and generated code (`dbgen`) |
| `internal/capture` | Page capture: browser control, cleaning, asset download |
| `internal/reviews` | Creating reviews; running a capture and storing its result |
| `internal/egress`, `internal/netguard` | The egress proxy and the public-address rules |
| `internal/objectstore` | S3-compatible storage for snapshots and assets |
| `internal/snaptoken` | Signed, short-lived links to a snapshot |
| `internal/jobs` | Job definitions and queue clients |
| `internal/httpserver` | Handlers for the app origin and the snapshot origin |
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
