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
page, give an email address and a name, and you are sent a sign-in link.
Locally no email leaves the machine: read it at <http://localhost:8025>.
Follow the link, confirm, and your review starts. When the capture finishes
you get a preview: accept it, or capture again. Snapshots are served from a
second origin, <http://localhost:8081>.

After changing code, run `task up` again to rebuild.

If a default port is taken, override it: `SERVER_PORT`, `SNAPSHOT_PORT`,
`POSTGRES_PORT`, `OBJECTSTORE_PORT`, `MAILPIT_UI_PORT`, `MAILPIT_SMTP_PORT`,
`CHROME_PORT`. For example `SERVER_PORT=18080 SNAPSHOT_PORT=18081 task up`.

## Signing in

There are no passwords. A person proves an email address is theirs by
following a link sent to it.

- **Starting a review** while signed out asks for an email address and a
  name. Nothing is captured until the link is followed: the review starts
  then, and belongs to that address.
- **Coming back**: <http://localhost:8080/signin> sends a new link to an
  address that has an account. It says the same thing whether or not the
  address has one.
- A link works once and for 15 minutes. Opening it only shows a button;
  pressing the button signs in. Mail scanners that open links therefore do
  not use them up.
- A session lasts 30 days from when it was last used, on that browser.
  **Sign out** ends it.
- At most 5 links an hour per address and 30 per IP address (an IPv6 /64
  counts as one). `LINKS_PER_EMAIL_PER_HOUR` and `LINKS_PER_IP_PER_HOUR`
  change that.
- Links and sessions are stored as hashes; the database does not hold
  anything that signs a person in.

A review can be opened only by its members. Until invitations exist, its
only member is its owner; anyone else is told it does not exist.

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
task backup:drill      # back up the running local stack, restore the backup and compare
```

## Deploying

One server, Docker Compose, Caddy in front. See
[`docs/deploy.md`](docs/deploy.md) for the first-time setup, the deploy
workflow, backups and restoring.

## Layout

| Path | Contents |
| --- | --- |
| `cmd/server` | HTTP server: pages and API |
| `cmd/worker` | Background job runner: captures, sign-in emails, clearing out expired sign-in data |
| `cmd/migrate` | Applies database migrations and exits |
| `cmd/egress` | Forward proxy that only connects to public addresses |
| `cmd/capture` | Command-line tool that freezes a page into a snapshot folder |
| `internal/store` | Connection pool, migrations, SQL queries and generated code (`dbgen`) |
| `internal/capture` | Page capture: browser control, cleaning, asset download |
| `internal/reviews` | Reviews, threads and comments, and who may touch them; running a capture and storing its result |
| `internal/auth` | Sign-in links, sessions and their rate limits |
| `internal/mail` | Sending email: Resend, SMTP for the local catcher, memory for tests |
| `internal/egress`, `internal/netguard` | The egress proxy and the public-address rules |
| `internal/objectstore` | S3-compatible storage for snapshots and assets |
| `internal/snaptoken` | Signed, short-lived links to a snapshot |
| `internal/jobs` | Job definitions and queue clients |
| `internal/httpserver` | Handlers for the app origin and the snapshot origin |
| `internal/web` | Embedded templates and built frontend bundles |
| `web` | TypeScript sources |
| `e2e` | Tests that run against the Compose stack |
| `deploy` | The production stack: Compose file, Caddy, deploy script, backups |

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
