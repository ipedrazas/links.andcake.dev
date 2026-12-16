# Plan: Snapshot & Comment

> Source PRD: `docs/PRD Snapshot & Comment — Google Docs-style review for any web page.md` (Dec 9, 2026)

## Architectural decisions

Durable decisions that apply across all phases. Requirement IDs (R1 to R20) refer to the PRD.

### Stack

- **Language and layout**: one Go module with three binaries: `server` (pages, JSON API, SSE, snapshot serving), `worker` (capture and email jobs), and `capture` (a CLI wrapping the same capture package, used by the spike and for debugging).
- **Database**: Postgres. `pgx` driver, `sqlc` for typed queries, `goose` for migrations. Migrations run as an explicit step (a Taskfile target locally, a one-shot Compose service on deploy), never implicitly at server start.
- **Jobs**: River (Postgres-backed queue). Capture, email sending and the daily digest are all River jobs. No separate broker.
- **Capture**: `chromedp` driving a headless Chrome container. Our own inliner and sanitiser in Go. SingleFile is AGPL-3.0 and is used only as a fidelity benchmark in the spike, never shipped or linked.
- **Object storage**: S3-compatible API. Tigris in production, MinIO in Compose and in tests. The bucket is private; bytes always reach browsers through our server.
- **Email**: a small sender interface. Resend in production, Mailpit in Compose, an in-memory fake in tests.
- **Frontend**: Go server-rendered pages (`html/template`) for everything except the review screen. TypeScript bundled with esbuild, no framework, producing two bundles: the review screen (comment panel) and the in-frame agent (selection, highlights). Type-checked with `tsc` in CI.
- **Real time**: server-sent events from server to browser. All writes are plain HTTP requests.

### Origins and isolation

- **App origin**: `links.andcake.dev`. Holds the session cookie (host-only, `HttpOnly`, `Secure`, `SameSite=Lax`).
- **Snapshot origin**: `snap.hiddenfield.dev`. A different registrable domain, so no cookie can ever be shared. It serves only snapshot documents, their assets and the agent bundle.
- **Frame**: snapshots render in an iframe with `sandbox="allow-scripts"` and no `allow-same-origin`, so the document gets an opaque origin.
- **Content security policy** on every snapshot response: nothing by default; scripts only from the agent bundle URL; styles, images and fonts only from the snapshot origin (inline styles allowed); no forms, no base URI; `frame-ancestors` limited to the app origin.
- **Agent injection**: the agent script tag is added at serve time, not stored in the snapshot, so the agent can be updated without touching immutable snapshots.
- **Frame and panel communication**: `postMessage` only. The agent reports document height (the parent sizes the iframe so the page scrolls as one), selection events and highlight positions. The parent sends the list of threads to highlight and focus commands. Links inside a snapshot do not navigate the frame; the agent asks the parent to open them in a new tab.
- **Snapshot access**: the app issues a short-lived HMAC-signed token for a snapshot after checking membership. The token is a path prefix on the snapshot origin, so relative asset URLs carry it automatically.

### Routes

App origin:

| Route | Purpose |
| --- | --- |
| `GET /` | Landing page with the "paste a URL" form |
| `POST /reviews` | Create a review and enqueue the first capture |
| `GET /reviews/{id}` | Review screen (capture progress, then preview, then the live review) |
| `POST /reviews/{id}/snapshots` | Retry capture, or capture a new version |
| `POST /reviews/{id}/accept` | Owner accepts the preview |
| `DELETE /reviews/{id}` | Owner deletes the review |
| `POST /reviews/{id}/members`, `DELETE /reviews/{id}/members/{userId}` | Invite and remove people |
| `GET /api/reviews/{id}/snapshot` | Status of the current snapshot, polled while it is being captured |
| `GET /api/reviews/{id}/threads` | Threads and comments for the current snapshot |
| `POST /api/reviews/{id}/threads` | New thread (selector plus first comment) |
| `POST /api/threads/{id}/comments` | Reply |
| `PATCH /api/comments/{id}`, `DELETE /api/comments/{id}` | Edit, delete |
| `POST /api/threads/{id}/resolve`, `POST /api/threads/{id}/reopen` | Resolve, reopen |
| `GET /api/reviews/{id}/events` | SSE stream |
| `GET /api/reviews/{id}/export.md` | Markdown export |
| `GET /signin`, `POST /auth/links` | Request a magic link |
| `GET /auth/verify`, `POST /auth/verify` | GET shows a confirm button, POST consumes the token |
| `POST /auth/signout` | End the session |
| `GET /abuse`, `POST /abuse` | Public takedown and abuse contact |
| `GET /admin/...` | Admin: list reports, disable a review or an account |
| `GET /healthz` | Liveness and readiness |

Snapshot origin:

| Route | Purpose |
| --- | --- |
| `GET /{token}/` | The snapshot document |
| `GET /{token}/a/{hash}` | A snapshot asset |
| `GET /agent.js` | The in-frame agent bundle |

### Schema

All public IDs are UUIDs (v7). Secrets (login tokens, session tokens) are stored as SHA-256 hashes only.

| Table | Key fields |
| --- | --- |
| `users` | id, email (unique, case-insensitive), display_name (null until chosen), is_admin, disabled_at, created_at |
| `reviews` | id, owner_id, title, source_url, current_snapshot_id, disabled_at, created_at |
| `snapshots` | id, review_id, version, status (pending, capturing, ready, failed), mode (full, reader), error, content_hash, storage_key, byte_size, captured_at, accepted_at |
| `assets` | hash (primary key), content_type, byte_size, storage_key |
| `snapshot_assets` | snapshot_id, asset_hash |
| `members` | review_id, user_id, role (owner, reviewer), notify (off, instant, digest; from phase 12), invited_at, joined_at, removed_at |
| `login_tokens` | token_hash, user_id, display_name and source_url (what the person typed when starting a review signed out), review_id (for invites, from phase 9), expires_at, used_at |
| `sessions` | token_hash, user_id, created_at, expires_at |
| `threads` | id, snapshot_id, author_id, selector (JSONB), status (open, resolved), resolved_by, resolved_at, created_at |
| `comments` | id, thread_id, author_id, body, created_at, edited_at, deleted_at |
| `events` | review_id, seq (per-review, monotonic), type, payload (JSONB), created_at |
| `abuse_reports` | id, review_id (nullable), reporter_email, body, status, created_at |
| `rate_limits` | key, window_start, count |

Rules that follow from the schema:

- A snapshot row never changes once `ready`. Retry and re-capture create a new row.
- Assets are content-addressed and shared across snapshots. Deleting a review deletes its snapshots and any assets no other snapshot uses.
- Deleting a comment keeps its row but erases its text. A deleted first comment shows as "deleted" while the thread has other comments; a thread with no comments left is removed, rows and all.
- Every mutation of a thread or comment writes an `events` row in the same transaction. This starts in phase 5, before live delivery exists, so phase 11 only adds the stream.

### Capture pipeline

1. Validate the URL: `http` or `https` only, public host only.
2. Load in headless Chrome, wait for network quiet with a hard timeout, scroll to trigger lazy loading.
3. Serialise the rendered DOM. Remove scripts, event-handler attributes, `javascript:` URLs, `<base>`, meta refresh, forms' actions, and nested frames.
4. Fetch each stylesheet, image and font through the browser (the spike found that separate downloads get refused by some sites); store it as a content-hashed asset; rewrite its URL to the relative `a/{hash}` form. Stylesheets get the same rewriting for the URLs inside them.
5. Store the rewritten HTML, record its hash, mark the snapshot `ready`.

Safety rules that apply from the first capture:

- **Private addresses**: Chrome runs on an isolated Docker network whose only way out is a filtering forward proxy we write in Go. The proxy resolves each host and refuses loopback, private, link-local and metadata addresses, checking the address it actually connects to. The Go asset fetcher uses the same dialer.
- **Limits**: 20 MB per snapshot, a per-asset cap, a cap on the number of assets, and a wall-clock limit per capture.
- **Sites that block capture**: some sites refuse server-side capture (Medium did in the spike). This is accepted for now: the capture fails with a clear reason. When the client is built, it can fetch and save the page from the owner's own browser, which removes the problem (decided 14 December 2026).

### Anchoring

- Each thread's selector is a W3C Web Annotation target holding a `TextQuoteSelector` (exact text plus about 32 characters either side) and a `TextPositionSelector` (offsets into the document's text content).
- Resolution tries position first and checks it against the quote, then falls back to quote search. A thread that cannot be anchored is still listed in the panel, marked as orphaned.
- The anchoring code is Hypothesis's anchoring module, copied in with its BSD-2-Clause notice (decided by the phase 2 spike, `docs/spikes/capture-spike.md`).
- Highlights are drawn with the CSS Custom Highlight API, not by wrapping text in elements as Hypothesis does. The snapshot's text is never altered, so stored positions keep their meaning. Browsers without the API (before Chrome 105, Safari 17.2, Firefox 140) show the threads without highlights.
- The frame is as tall as its page and never scrolls by itself, so a passage's distance from the top of the frame is also where its thread goes in the panel.
- A passage found by searching for its quote is accepted if the text matches exactly, or if the match scores at least 0.7 on Hypothesis's scale. A weaker match is treated as not found: a highlight on the wrong text is worse than an orphaned thread.

### Identity and permissions

- **Magic links**: single use, 15-minute expiry for sign-in and 7 days for invites, bound to one user. The GET page only shows a confirm button and the POST consumes the token, so email scanners that prefetch links don't burn them.
- **Sessions**: opaque random token in a cookie, 30-day sliding expiry.
- **Starting a review signed out**: the page address, email and name are held with the sign-in link, and the review is created when the link is confirmed. Nothing is captured, and no name is set, on the say-so of someone who has not shown they own the address (decided in phase 8).
- **Link secrets never rest in the queue**: the web request only queues "send a link to this address"; the worker makes the secret, stores its hash and sends it.
- **Membership is the access rule from phase 8 on**: the `members` table arrived with sign-in, with the owner as the only member until phase 9 adds invitations. To anyone who is not a member a review does not exist (404).
- **Rate limits**: fixed one-hour windows counted in Postgres. Sign-in links: 5 per address, 30 per IP address (IPv6 by /64).
- **Authorisation**: one policy function per action, implementing the PRD's "who can do what" table, called by every handler. Disabled reviews and accounts are refused in the same place.
- **CSRF**: `SameSite=Lax` plus an origin check on every state-changing request.

### Local development, tests and CI

- **Compose services**: `postgres`, `minio`, `mailpit`, `chrome`, `server`, `worker`, and a one-shot `migrate`. Production has its own Compose file, `deploy/compose.yaml`, with Caddy (TLS for both domains) and a backup service, and without the object store and mail catcher.
- **Taskfile targets**: `dev`, `up`, `down`, `generate` (sqlc and the TypeScript bundles), `migrate`, `lint`, `test` (unit), `test:integration`, `test:e2e`, `build`, and `ci` (everything CI runs, in order). CI calls Taskfile targets only, so local and CI runs are the same commands.
- **Test levels**:
  - Unit: plain `go test`, no containers.
  - Integration: Testcontainers for Postgres and MinIO, behind a build tag. Each test package gets a migrated database.
  - Capture: a local fixture site served by the test, captured through a Chrome container started by Testcontainers. No test touches the public internet.
  - End to end: the Compose stack plus a small `chromedp` suite in Go that drives the real UI.
- **GitHub Actions**:
  - `lint`: `golangci-lint`, `go vet`, `sqlc` generated-code drift check, `tsc`, formatting.
  - `test`: unit and integration tests.
  - `e2e`: Compose stack and the browser suite; uploads screenshots on failure.
  - `build`: builds the `server` and `worker` images and, on `main`, pushes them to GHCR.
  - `deploy` (from phase 8): manual approval, then SSH to the VPS, pull images, run `migrate`, restart.

---

## Phase 1: Walking skeleton

**User stories**: none (foundation for all)

### What to build

The thinnest path through every layer and every tool. The server answers a health check that reads from Postgres, a first migration exists, the worker starts and runs a no-op job, and the TypeScript build produces a bundle that a placeholder page loads. Compose brings the whole thing up, the Taskfile wraps every common command, and CI runs lint, tests and an image build on every push.

### Acceptance criteria

- [ ] `task up` starts Postgres, MinIO, Mailpit, Chrome, server and worker, and `GET /healthz` reports the database as reachable
- [ ] `task migrate` applies migrations; `task generate` regenerates sqlc code and the TypeScript bundles with no diff on a clean tree
- [ ] One integration test runs a query against a Testcontainers Postgres
- [ ] One job is enqueued by the server and completed by the worker
- [ ] `task ci` passes locally and the same targets pass in GitHub Actions
- [ ] The `README` explains how to run and test the project

---

## Phase 2: Capture spike

**User stories**: Milestone 1

### What to build

A `capture` CLI that takes a URL and writes a snapshot (HTML plus assets) to a local folder, using the pipeline described above in its first rough form. Run it over 20 real posts across Substack, Medium, WordPress, Ghost and personal sites, and score each one. Run SingleFile over the same corpus as a benchmark. Open a few snapshots with the stock Hypothesis client embedded to test the commenting experience and to judge its anchoring code. The output is a short written report and three decisions.

### Acceptance criteria

- [ ] The CLI captures a URL to a folder that opens offline with no network requests and no scripts
- [ ] A corpus list of 20 URLs is checked in, with a scoring sheet (layout, images, fonts, text complete, banners)
- [ ] The report states how many captures are acceptable, compared with the SingleFile benchmark, and lists the main failure causes
- [ ] The stock Hypothesis client has been tried on at least three snapshots, with notes
- [ ] Decision recorded: vendor Hypothesis anchoring or write our own
- [ ] Decision recorded: whether our inliner is good enough to continue, and what phase 14 must fix
- [ ] Decision recorded: wait strategy and timeouts for capture

---

## Phase 3: Create a review from a URL

**User stories**: R1, R2, R3

### What to build

A person pastes a URL on the landing page and lands on a review screen that shows capture progress, then the frozen page. The capture runs as a worker job through the filtering proxy, stores HTML and assets in object storage, and marks the snapshot ready. The snapshot is served from the snapshot origin under a signed token, inside the sandboxed frame, with the content security policy applied. The review header shows the source URL, capture date and a link to the original. There is no sign-in yet; in this phase and up to phase 7 the app runs with a single implicit development user.

### Acceptance criteria

- [ ] Pasting a public URL produces a review whose snapshot renders with styles, images and fonts
- [ ] The stored snapshot contains no scripts, event-handler attributes or `javascript:` URLs (tested with a hostile fixture page)
- [ ] The frame is sandboxed without `allow-same-origin`, and snapshot responses carry the agreed CSP
- [ ] A snapshot URL with a missing, altered or expired token is refused
- [ ] URLs that resolve to private, loopback, link-local or metadata addresses are refused, including through a redirect and through a sub-resource
- [ ] Captures over the size, asset-count or time limits fail with a clear status
- [ ] The header shows source URL, capture date and a link to the original
- [ ] Capture tests run against a local fixture site, not the internet

---

## Phase 4: Preview and retry

**User stories**: R4

### What to build

After capture the owner sees the snapshot as a preview with two choices: accept it, or retry. Retry creates a new snapshot row and a new capture job; the failed or rejected one is kept for the acceptance-rate metric but not shown. Failed captures show the reason and the same retry button. A review is only "live" (commentable, and later inviteable) once a snapshot is accepted.

### Acceptance criteria

- [ ] A ready snapshot shows as a preview with Accept and Retry
- [ ] Retry produces a new snapshot and the preview updates when it is ready
- [ ] A failed capture shows a readable reason and can be retried
- [ ] A capture that a site answered with a bot check counts as failed, with that reason
- [ ] Commenting is unavailable until a snapshot is accepted
- [ ] Accepted-without-retry can be counted from the data (first success metric)

---

## Phase 5: Comment on a selection

**User stories**: R6, R7

### What to build

The core interaction. Selecting text in the snapshot shows a Comment button; submitting creates a thread anchored to the selection, and the passage is highlighted. Threads appear in a side panel, each aligned vertically with its highlight, with overlapping threads stacked without covering each other. Clicking a highlight focuses its thread and clicking a thread scrolls to its highlight. On narrow screens the panel becomes a drawer. Each mutation also writes an event row, though nothing reads them yet.

### Acceptance criteria

- [ ] Selecting text and commenting creates a thread with both selectors stored
- [ ] After a reload, every highlight is restored in the same place
- [ ] Selections spanning several elements, and selections inside links and inline formatting, anchor correctly
- [ ] Threads align with their highlights and do not overlap one another
- [ ] Clicking a highlight focuses the thread, and clicking a thread scrolls to the highlight
- [ ] A selector that cannot be resolved leaves the thread listed as orphaned rather than lost
- [ ] The layout works at phone, tablet and desktop widths
- [ ] An end-to-end browser test covers select, comment, reload, highlight restored

---

## Phase 6: Replies, edit, delete

**User stories**: R8, R9

### What to build

Anyone in the review can reply to a thread; replies are flat and in time order. Authors can edit and delete their own comments and replies. Edited comments show an "edited" mark. Deletion follows the soft-delete rule in the schema section. A second development user can be selected, so "own only" can be exercised before real sign-in exists.

### Acceptance criteria

- [ ] Replies appear under the thread in time order
- [ ] An author can edit their own comment, and it shows as edited
- [ ] An author can delete their own comment or reply
- [ ] Deleting a first comment that has replies leaves a "deleted" placeholder; with no replies, the thread and highlight disappear
- [ ] Editing or deleting someone else's comment is refused by the server, not just hidden in the UI
- [ ] Comment bodies are rendered as text, never as HTML

---

## Phase 7: Resolve and reopen

**User stories**: R10, R11

### What to build

The thread's author and the review owner can resolve a thread and reopen it. Resolved threads and their highlights are hidden by default, with a toggle in the panel to show them, in a muted style. The thread records who resolved it and when.

### Acceptance criteria

- [ ] The thread author and the review owner can resolve and reopen
- [ ] Another reviewer cannot, and the server refuses the request
- [ ] Resolved threads and highlights are hidden by default
- [ ] The toggle shows them, visibly distinct from open threads
- [ ] A resolved thread shows who resolved it and when

---

## Phase 8: Owner sign-in and first deploy

**User stories**: R12, R14

### What to build

Real identity replaces the development user. Creating a review now asks for an email and display name and sends a magic link through Resend; following it and confirming starts a session. A sign-in page lets a returning person request a new link by email. Reviews belong to their owner and nobody else can open them. Sign-up and link requests get a basic rate limit now, because this phase also puts the app on the internet: the production Compose file, Caddy for both domains, the deploy workflow, and backups for Postgres.

### Acceptance criteria

- [ ] Creating a review requires email and display name and sends a magic link (visible in Mailpit locally)
- [ ] The link signs the person in only after the confirm step, works once, and expires
- [ ] A session survives a browser restart; sign-out ends it
- [ ] A new link can be requested by email; the response is the same whether or not the address is known
- [ ] A review cannot be opened by anyone but its owner
- [ ] State-changing requests from another origin are refused
- [ ] Link requests are rate limited per email and per IP
- [ ] The app runs at `links.andcake.dev` with snapshots on `snap.hiddenfield.dev`, both over TLS
- [ ] The deploy workflow runs migrations, restarts services, and checks `/healthz`
- [ ] Postgres is backed up on a schedule and a restore has been tested once

---

## Phase 9: Invites and access control

**User stories**: R13, R15

### What to build

The owner invites reviewers by email from the review screen. Each invitee gets a personal magic link, picks a display name on first visit, and lands in the review. The owner sees the member list with joined or pending status, can re-send an invite and can remove someone; removal takes effect on the next request, including for snapshot tokens already issued once they expire. The full permission table from the PRD is enforced through the single policy function. Pages carry `noindex`. This phase ends with a real review among two or three friends.

### Acceptance criteria

- [ ] The owner can invite by email, and the invitee receives a personal link
- [ ] A first-time invitee chooses a display name before seeing the review
- [ ] An invitee who already has an account joins without choosing a name again
- [ ] People who are not members cannot open the review, its API, its event stream or its snapshot
- [ ] A removed member loses access; their existing comments stay
- [ ] Every cell of the PRD's "who can do what" table has a test
- [ ] Only the owner can invite, remove and delete the review
- [ ] Deleting a review removes its snapshots and any assets nothing else uses
- [ ] Review pages and snapshot responses are marked `noindex`
- [ ] Used for a real review with at least two invited people

---

## Phase 10: Abuse handling

**User stories**: R19, R20

### What to build

Rate limits on sign-ups, captures and invites, per account and per IP, backed by Postgres so they survive restarts. A public abuse and takedown page reachable from every review and from the landing page, which stores a report and emails the admins. An admin area where an admin can read reports and disable a review or an account. A disabled review shows a neutral notice to its members and its snapshot stops being served.

### Acceptance criteria

- [ ] Captures, invites and sign-ups are limited per account and per IP, with a clear message when a limit is hit
- [ ] The abuse page accepts a report without sign-in and is itself rate limited
- [ ] Admins are notified of new reports by email
- [ ] An admin can disable and re-enable a review; a disabled review's snapshot is no longer served
- [ ] An admin can disable an account; its sessions end and it cannot sign in
- [ ] Admin routes are refused for everyone who is not an admin
- [ ] Limits are configurable without a code change

---

## Phase 11: Live updates

**User stories**: R18

### What to build

New threads, replies, edits, deletes, resolves and reopens appear for everyone in the review without a refresh. The server streams the review's event rows over SSE, using Postgres `LISTEN/NOTIFY` to wake the stream. The client applies events to the panel and highlights. On reconnect the client sends the last sequence number it saw and receives what it missed, or refetches the thread list if the gap is too old.

### Acceptance criteria

- [ ] A change made in one browser appears in another within about a second
- [ ] All six change types are delivered and applied
- [ ] After a dropped connection the client catches up with no missing or duplicated items
- [ ] A removed member's stream is closed
- [ ] Streams send keep-alives and work through Caddy without buffering
- [ ] An end-to-end test with two browser sessions covers comment and resolve

---

## Phase 12: Email notifications

**User stories**: R16

### What to build

An email when someone replies to a thread you started or took part in, and when someone comments on a review you own. Each member chooses instant, daily digest or off, per review. Instant emails are batched over a short window so a burst of replies becomes one message. The digest is a scheduled job. Every email has a one-click unsubscribe link that works without signing in, and links straight to the thread.

### Acceptance criteria

- [ ] A reply notifies the thread's participants, except the person who wrote it
- [ ] A new thread notifies the review owner
- [ ] Members can choose instant, digest or off per review
- [ ] Several events in a short window produce one email
- [ ] The daily digest groups activity by review and is skipped when there is none
- [ ] The unsubscribe link works without a session
- [ ] Removed members and disabled accounts receive nothing

---

## Phase 13: Markdown export

**User stories**: R17

### What to build

A member can download all comments for a review as a Markdown file. Threads are in document order, each under its quoted passage as a block quote, followed by the comments with author and time. Resolved threads are included and marked. The file starts with the title, source URL and capture date.

### Acceptance criteria

- [ ] The export downloads as a `.md` file from the review screen
- [ ] Threads are in document order, grouped under their quoted passage
- [ ] Each comment shows author and time; resolved threads are marked
- [ ] Deleted comments are left out
- [ ] Text that looks like Markdown in a comment or quote is escaped so the file's structure holds
- [ ] Only members can export

---

## Phase 14: Reader view and banner handling

**User stories**: PRD risks table (capture fails or looks wrong), reader-view fallback from Technical approach

### What to build

Two improvements to capture quality, guided by the failure causes found in phase 2. First, common cookie and consent banners are dismissed or hidden before serialising. Second, a reader view: the main article is extracted and stored as a second kind of snapshot with our own clean styling. In the preview the owner can switch between full page and reader view and accept either one. Re-run the phase 2 corpus to measure the change.

### Acceptance criteria

- [ ] Fixture pages with common consent banners capture without the banner
- [ ] The preview offers full page and reader view, and either can be accepted
- [ ] A reader-view snapshot supports commenting exactly like a full one
- [ ] The corpus acceptance rate is measured again and recorded against the phase 2 figure
- [ ] The 90% accepted-without-retry target is met on the corpus, or the gap is documented

---

## Phase 15: New snapshot versions

**User stories**: R5

### What to build

The owner can capture a new version of the page later. Each version keeps its own threads, and a version switcher in the header lets anyone read an older version with its comments. When a new version is accepted, the owner can choose to carry open threads forward: each is re-anchored by its text quote, and those that no longer match are listed as orphaned on the new version so nothing is silently dropped.

### Acceptance criteria

- [ ] The owner can capture a new version of an existing review, through the same preview and accept step
- [ ] Older versions remain readable with their threads
- [ ] The header shows which version is being viewed and its capture date
- [ ] Carrying threads forward re-anchors those whose quoted text still exists
- [ ] Threads that cannot be re-anchored appear as orphaned, with their original quote shown
- [ ] Resolved threads are not carried forward
