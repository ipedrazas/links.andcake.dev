# PRD: Snapshot & Comment — Google Docs-style review for any web page

Dec 9, 2026 · @Ivan

## Summary

Snapshot & Comment is a web app that turns any public web page into a frozen, shareable copy that invited people can comment on Google Docs-style. Paste a URL, get a review link, and collaborators select text to leave comments, reply in threads, and resolve them when done.

**Problem.** Blogs and articles rarely support inline feedback. When a friend asks for comments on a post, the options are a long email that quotes passages, or a browser extension every reviewer must install. Existing annotation tools read the live page, so comments drift or break when the author edits the post, which is exactly what happens after feedback.

**Approach.** Capture a snapshot of the page at review time, render it in our app, and anchor comments to that fixed copy. Reviewers join through a magic link with a display name, so there is no install and no account to create.

## Goals and non-goals

v1 succeeds if a person can go from a blog URL to a shared review link in under a minute, and reviewers can comment without installing anything.

**Goals (v1)**

- Create a review from a public URL by capturing a snapshot of the page.
- Comment on any text selection in the snapshot.
- Reply to comments in threads.
- Let the comment's author resolve it, and reopen it.
- Join a review through a magic link with a display name, no password.
- Work as a responsive web app in current desktop browsers.

**Non-goals (v1)**

- Commenting on images, video, embeds or page regions (text selection only).
- Live pages that update after the snapshot is taken.
- Browser extensions, desktop or mobile apps.
- Pages behind a login or paywall.
- Suggested edits, tracked changes, or reactions.
- Public, discoverable reviews or a social feed.

## Users and scenarios

The first users are small, trusted groups of 2 to 10 people giving feedback on one piece of writing.

| Role | Who | What they need |
| --- | --- | --- |
| Owner | Person who creates the review (may or may not be the writer) | Paste a URL, invite people, see all feedback in one place |
| Reviewer | Friend or colleague with the link | Read, select text, comment and reply with no setup |
| Writer | Author of the original page | Read the feedback in context and work through it |

**Core scenarios**

1. A friend shares a blog post and asks for feedback. The owner creates a review and sends the writer the link; both comment and discuss.
2. A writer creates a review of their own draft post and sends it to three readers before promoting it.
3. A small team reviews a competitor's or partner's page and discusses specific passages.

## Existing alternatives

Web annotation already exists; our difference is a frozen snapshot plus a review workflow (resolve, review status) with no install or account.

| Product | How it works | Gap for our use case |
| --- | --- | --- |
| [Hypothesis](https://web.hypothes.is/help/what-is-the-via-proxy/) | Extension, or a proxy ("via") that serves the live page; private groups; threaded replies | Live page, so comments can drift after edits; account required; no resolve |
| [AnnotateWeb](https://www.producthunt.com/products/annotateweb/reviews) | Open source, share annotations by URL, no extension or sign-up | Small project; unclear on snapshots and threads |
| [Annotent](https://chromewebstore.google.com/detail/annotent/jipodajccmdhnjfdhnoaapehdbfgnkmh), [Leafy](https://chromewebstore.google.com/detail/leafy/doohbmfpjanoimbigjbjocanpenbfkkh) | Browser extensions with threaded comments for teams | Every reviewer must install an extension; live page |

We will reuse Hypothesis's open-source anchoring code but not its backend; the trade-off is set out under Technical approach.

## Functional requirements

Requirements are grouped by area; P0 ships in v1, P1 follows soon after.

| ID | Area | Requirement | Priority |
| --- | --- | --- | --- |
| R1 | Snapshot | Owner pastes a public URL; the system captures the rendered page (HTML, CSS, images, fonts) and stores it as an immutable snapshot | P0 |
| R2 | Snapshot | Scripts are stripped from the snapshot; it renders in a sandboxed frame | P0 |
| R3 | Snapshot | The review shows the source URL, capture date, and a link to the original | P0 |
| R4 | Snapshot | Owner sees a preview and can retry capture if the page looks broken | P0 |
| R5 | Snapshot | Owner can capture a new version later; old comments stay with their version | P1 |
| R6 | Comments | Selecting text shows a "Comment" button; the comment is anchored to that selection and highlighted | P0 |
| R7 | Comments | Comments appear in a side panel, aligned with their highlight; clicking one scrolls to the other | P0 |
| R8 | Comments | Anyone in the review can reply to a comment; replies are flat, in time order | P0 |
| R9 | Comments | Authors can edit and delete their own comments and replies | P0 |
| R10 | Resolve | The comment's author (and the review owner) can resolve a thread and reopen it | P0 |
| R11 | Resolve | Resolved threads are hidden by default, with a toggle to show them | P0 |
| R12 | Identity | Owner enters an email and display name and receives a magic sign-in link | P0 |
| R13 | Identity | Owner invites reviewers by email; each gets a personal magic link and picks a display name on first visit | P0 |
| R14 | Identity | A session cookie keeps reviewers signed in on that browser; a new link can be requested by email | P0 |
| R15 | Access | Only invited people can open a review; the owner can remove someone | P0 |
| R16 | Notifications | Email when someone replies to your thread or comments on a review you own (daily digest option) | P1 |
| R17 | Export | Export all comments as Markdown, grouped by quoted passage | P1 |
| R18 | Real time | New comments, replies, edits and resolves appear for everyone in the review without a refresh | P1 |
| R19 | Abuse | Rate limits on sign-ups, captures and invites per account and per IP | P0 |
| R20 | Abuse | A public takedown and abuse contact; admins can disable a review or an account | P0 |

**Who can do what**

| Action | Owner | Comment author | Other reviewer |
| --- | --- | --- | --- |
| Comment, reply | Yes | Yes | Yes |
| Edit or delete a comment | Own only | Own only | Own only |
| Resolve or reopen a thread | Yes | Yes | No |
| Invite or remove people | Yes | No | No |
| Delete the review | Yes | No | No |

## Key user flow

The owner creates and checks the snapshot before anyone is invited. Reviewers then need only a link and a name before they can comment.

&#91;embedded content: review flow · owner on top, reviewers below\]

The preview check is the owner's one chance to catch a broken capture. After that, every reviewer sees the same frozen page.

## Technical approach

The proposed approach captures with a headless browser, stores a single self-contained HTML file, and anchors comments with W3C Web Annotation selectors.

**Snapshot capture**

- Load the URL in a headless browser (for example chromedp or Playwright for Go) so client-rendered pages are captured after scripts run.
- Serialize the rendered DOM into one self-contained HTML file with inlined CSS and assets (the approach used by tools like SingleFile), then strip all scripts and event handlers.
- Optionally extract the main article (Readability-style) as a fallback "reader view" when the full page is cluttered or breaks.
- Store the file in object storage, keyed by a content hash, and never change it.

**Rendering**

- Serve snapshots from a separate origin, inside a sandboxed iframe, so captured content can't touch the app or its cookies.
- A small script injected by us (not from the page) handles selection, highlights, and messaging with the comment panel.

**Anchoring**

- Store each comment's target as a W3C Web Annotation with a TextQuoteSelector (exact text plus \~32 characters before and after) and a TextPositionSelector (character offsets).
- Because the snapshot never changes, anchors should resolve every time; the quote selector is a safety net and is what makes re-anchoring to a newer snapshot (R5) possible later.

**Data model (sketch)**

| Entity | Key fields |
| --- | --- |
| Review | id, owner\_id, title, source\_url, created\_at |
| Snapshot | id, review\_id, captured\_at, storage\_key, content\_hash |
| Member | review\_id, user\_id, role (owner, reviewer), invited\_at |
| User | id, email, display\_name |
| Thread | id, snapshot\_id, author\_id, selector (JSON), status (open, resolved), resolved\_by, resolved\_at |
| Comment | id, thread\_id, author\_id, body, created\_at, edited\_at |

**Stack suggestion**: a Go backend (API, websockets and capture workers), a TypeScript frontend, Postgres, object storage for snapshots, a worker queue for capture jobs, and transactional email for magic links. Real-time updates (R18) go over websockets or server-sent events, with a reconnect that refetches the thread list.

**Build on Hypothesis?**

The recommendation is to reuse Hypothesis's anchoring code and build our own backend in Go, rather than fork the whole stack.

- **License.** Both the [server (h)](https://github.com/hypothesis/h) and the [client](https://github.com/hypothesis/client) are BSD-2-Clause: commercial and closed-source use is allowed, as long as we keep the copyright notice and license text. Bundled third-party parts carry their own licenses.
- **The client** is a JavaScript sidebar that can be embedded in a page with one script tag. Its most valuable part for us is the anchoring and highlighting code, which is mature and handles messy real-world pages.
- **The server (h)** is a large Python (Pyramid) app that also runs the hypothes.is website, with its own accounts, groups and moderation. It needs several supporting services, and the repo documents development setup, not production hosting.
- **Gaps either way.** Hypothesis has no resolve, no snapshotting, and password accounts rather than magic links, so all three would be custom work inside someone else's codebase.

In the capture spike (milestone 1) we embed the stock client in our snapshots against hypothes.is to test the experience before writing our own UI.

## Risks

The biggest risk is hosting copies of other people's content; keeping reviews private and invite-only is the main mitigation.

| Risk | Impact | Mitigation |
| --- | --- | --- |
| Copyright: we store and show a copy of a third-party page | Takedown requests, legal exposure if reviews become public | Invite-only reviews, no indexing (noindex, no public listing), clear attribution and link to the original, a takedown contact and process; get legal advice before any public sharing |
| Malicious or hostile pages | Script injection, phishing inside our domain | Strip scripts, sandboxed iframe on a separate origin, content security policy |
| Capture fails or looks wrong (lazy-loaded images, cookie banners, bot blocking) | Broken snapshot, bad first impression | Preview before sharing, retry, reader-view fallback, auto-dismiss common consent banners |
| Server-side fetching abused (fetching internal addresses) | Security incident | Block private IP ranges and non-HTTP schemes, rate-limit captures |
| Magic links forwarded | Someone uninvited joins under another name | Links bound to an invited email, short expiry, owner can remove members |
| Storage cost | Large pages add up | Size cap per snapshot (for example 20 MB), deduplicate by hash, delete with the review |

This PRD is not legal advice; because the product is open to strangers, the copyright point needs a proper legal check before public launch.

## Decisions and success metrics

**Decisions**

| Question | Decision |
| --- | --- |
| Personal tool or product for strangers? | Product for strangers. It starts with friends, but we can't control who signs up, so abuse handling, rate limits and takedowns are in scope for v1 |
| Invite by email or shareable link? | Invite by email only for now |
| Special status for the page's writer? | No. We often won't know who wrote the page; everyone in a review is an owner or a reviewer |
| Real-time updates? | Wanted. Design for live updates from the start (R18) |
| Build on Hypothesis? | Reuse its client and anchoring code; our own backend in Go (see Technical approach). Trial the stock client in milestone 1 |
| Pricing? | Free for now; abuse limits (R19) still apply |
| Data retention? | Keep all data for now; add retention controls later if storage or policy needs them. Owners can still delete a review |

**Success metrics (first 3 months)**

| Metric | Target |
| --- | --- |
| Captures that the owner accepts without retry | 90% or more |
| Time from pasting a URL to sending invites | Under 60 seconds |
| Invited reviewers who leave at least one comment | 50% or more |
| Reviews with at least one reply (real discussion) | 40% or more |

## Milestones

The build splits into four phases. Each one ends with something usable, and phase 3 is the first real use with your friend's post.

1. **Capture spike.** Snapshot 20 real blog posts (Substack, Medium, WordPress, Ghost, personal sites) and measure how many render correctly. Trial the stock Hypothesis client on those snapshots. This de-risks the core idea first.
2. **Core review loop.** Create a review, render the snapshot, select text, comment, reply, resolve. Single user, no auth.
3. **Identity and sharing.** Magic links, invites, display names, access control. Use it for real with 2 or 3 friends.
4. **Polish for v1.** Email notifications, Markdown export, capture retry and reader-view fallback, security hardening.
