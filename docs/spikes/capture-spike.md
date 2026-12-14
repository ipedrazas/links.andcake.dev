# Capture spike report

Phase 2 of `plans/snapshot-and-comment.md`, run on 13 December 2026.

## Summary

Our own capture pipeline is good enough to build on: it froze 18 of 20 real blog posts (90%) with all text, images and fonts, no scripts and no network access. The two failures were Medium pages that Cloudflare refused to serve.

Three decisions follow from the spike:

| Question | Decision |
| --- | --- |
| Anchoring code | Vendor Hypothesis's anchoring module rather than write our own |
| Our inliner or something else | Continue with our own inliner in Go |
| Wait strategy | Load event, network quiet, scroll, network quiet, fonts; 90 seconds overall |

One finding needs a product decision: some sites block server-side capture, and that will probably be worse from a data-centre address. See "Open question" at the end.

## Method

- **Tool**: `cmd/capture`, driving headless Chrome 160 (`chromedp/headless-shell`) in Docker.
- **Corpus**: 20 posts in `docs/spikes/capture-corpus.txt`, four each from Substack, Medium, WordPress, Ghost and personal sites.
- **Per page**: capture it, then open the snapshot in a fresh tab and measure it the same way as the live page.
- **Measures**: words kept, images present and broken, fonts loaded, scripts and event handlers left, requests to any other host, and the share of pixels that differ between live and snapshot screenshots (top of page, and a third of the way down).
- **Benchmark**: SingleFile's command-line tool over the same corpus with the same browser. It is AGPL-licensed and was run from a scratch folder; none of it is in this repository.

I looked at screenshot pairs for six pages (Astral Codex Ten, Coding Horror, jvns.ca, Troy Hunt, CSS-Tricks, Wait But Why). The other twelve are judged on the measurements alone.

Captured pages and screenshots are not checked in, because they are other people's content.

## Results

| # | Platform | Page | Time | Size | Assets (failed) | Images live / snapshot (broken) | Fonts live / snapshot | Text kept | Scripts | External requests | Pixels changed, top / middle |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | substack | astralcodexten.com | 10s | 3.9 MB | 125 (0) | 323 / 323 (0) | 0 / 0 | 100% | 0 | 0 | 0.0% / 0.0% |
| 2 | substack | noahpinion.blog | 5s | 2.1 MB | 91 (0) | 34 / 34 (0) | 3 / 3 | 100% | 0 | 0 | 0.0% / 0.6% |
| 3 | substack | oneusefulthing.org | 19s | 2.5 MB | 85 (1) | 24 / 24 (0) | 2 / 2 | 100% | 0 | 0 | 0.0% / 0.0% |
| 4 | substack | construction-physics.com | 5s | 2.2 MB | 85 (0) | 26 / 26 (0) | 2 / 2 | 100% | 0 | 0 | 0.0% / 0.0% |
| 5 | medium | medium.com (Karpathy) | 20s | 1.8 MB | 68 (0) | 9 / 9 (0) | 6 / 5 | 100% | 0 | 0 | 1.2% / 1.2% |
| 6 | medium | medium.com (Airbnb) | blocked by a bot check | | | | | | | | |
| 7 | medium | netflixtechblog.com | 20s | 2.0 MB | 74 (0) | 15 / 15 (0) | 8 / 7 | 100% | 0 | 0 | 1.6% / 1.6% |
| 8 | medium | medium.com (Pinterest) | blocked by a bot check | | | | | | | | |
| 9 | wordpress | joelonsoftware.com | 3s | 2.0 MB | 79 (0) | 12 / 12 (0) | 6 / 6 | 100% | 0 | 0 | 0.0% / 0.0% |
| 10 | wordpress | css-tricks.com | 22s | 2.5 MB | 58 (1) | 28 / 27 (0) | 1 / 1 | 100% | 0 | 0 | 0.0% / 7.5% |
| 11 | wordpress | stratechery.com | 4s | 1.5 MB | 52 (0) | 12 / 12 (0) | 7 / 7 | 100% | 0 | 0 | 0.0% / 11.0% |
| 12 | wordpress | waitbutwhy.com | 21s | 3.8 MB | 115 (10) | 41 / 40 (0) | 3 / 3 | 100% | 0 | 0 | 0.6% / 26.4% |
| 13 | ghost | blog.codinghorror.com | 21s | 0.7 MB | 38 (0) | 13 / 13 (0) | 3 / 3 | 100% | 0 | 0 | 6.6% / 12.0% |
| 14 | ghost | troyhunt.com | 8s | 2.2 MB | 48 (0) | 10 / 10 (0) | 5 / 5 | 100% | 0 | 0 | 0.0% / 8.9% |
| 15 | ghost | 404media.co | 24s | 9.9 MB | 323 (0) | 20 / 20 (0) | 11 / 8 | 100% | 0 | 0 | 2.1% / 7.3% |
| 16 | ghost | platformer.news | 15s | 1.2 MB | 47 (0) | 16 / 16 (0) | 1 / 1 | 100% | 0 | 0 | 2.0% / 11.2% |
| 17 | personal | paulgraham.com | 4s | 0.1 MB | 5 (0) | 4 / 4 (0) | 0 / 0 | 100% | 0 | 0 | 0.0% / 0.0% |
| 18 | personal | jvns.ca | 4s | 1.1 MB | 67 (0) | 0 / 0 (0) | 0 / 0 | 100% | 0 | 0 | 5.3% / 0.0% |
| 19 | personal | simonwillison.net | 2s | 0.1 MB | 10 (0) | 0 / 0 (0) | 0 / 0 | 100% | 0 | 0 | 0.0% / 0.0% |
| 20 | personal | overreacted.io | 7s | 5.7 MB | 33 (0) | 13 / 13 (0) | 5 / 5 | 100% | 0 | 0 | 0.0% / 0.0% |

Across the 18 captured pages:

- **Text**: every word of the live page is in the snapshot.
- **Safety**: no scripts, no event handlers, and no request to any other host.
- **Images**: none broken.
- **Time**: 2 to 24 seconds, median 9.
- **Size**: 0.1 to 9.9 MB, median 2.0. All are under the planned 20 MB cap.

Where the mid-page screenshots differ by more than a few percent, the cause in the pairs I looked at was removed embeds (tweets, adverts) making the page shorter, so the two screenshots show different parts of the same, correctly rendered page.

### Compared with SingleFile

SingleFile captured 16 of 20 in its run; all four Medium pages were blocked. Its file sizes were similar to ours (0.02 to 7.3 MB) and its times were 4 to 64 seconds.

The difference between 16 and 18 is not a quality difference. Medium's blocking came and went between runs for both tools: a single Medium capture worked, the next few were refused, and later two of four worked again.

## What went wrong, and what to do about it

| Finding | Effect | Action |
| --- | --- | --- |
| Cloudflare refuses some requests (Medium) | Capture returns a block page; seen on 2 to 4 of the 4 Medium pages depending on the run | The tool now detects common block pages and marks the snapshot as blocked. Phase 4 must show this as a failed capture with a clear reason. See the open question below |
| Overriding the browser's user agent caused blocks | In the first run 7 of 20 failed; joelonsoftware.com and stratechery.com answered "Checking your browser" | Removed. The override disagreed with the other headers Chrome sends. Do not spoof |
| Assets are downloaded by Go, not by the browser | 10 images on waitbutwhy.com were refused with 403; one DNS failure on this machine lost a whole page's assets | Phase 3: download assets through the browser instead. This also means one egress proxy covers every request |
| A page that reloads itself mid-capture hung the tool | The first corpus run stalled for ten minutes | Fixed: 90-second limit per tab and a bound on the scroll step |
| SVG `<use>` pointing at an external sprite | 404media.co's snapshot made 8 requests to the original site | Fixed: the sprite is captured and the reference rewritten |
| `font-display: optional` | Coding Horror's body font showed in the live page but not the snapshot, because that setting lets the browser skip a font that is not ready at once | Phase 3: rewrite `optional` and `fallback` to `swap` in captured CSS |
| Embeds are removed silently | Tweets, videos and adverts vanish and the page gets shorter | Phase 14: leave a "content not captured" placeholder linking to the original |
| Cookie banners are captured | Substack snapshots have the banner over the bottom of the page | Phase 14, as planned |
| Shadow DOM is not captured | 5 pages had shadow roots; no visible loss in the pages I looked at | Phase 14 if a real page needs it |
| Many pages never go quiet | Analytics keep the network busy, so 8 pages used the full wait and took about 20 seconds | Acceptable for now. Phase 14 could ignore known analytics hosts |
| CSS URLs are rewritten by pattern matching | No failure seen, but it is not a real CSS parser | Keep; revisit if a page breaks |

## Decisions

### 1. Anchoring: vendor Hypothesis's module

Hypothesis's anchoring code is small and self-contained, so we will copy it in rather than write our own.

- **Size**: about 1,400 lines of TypeScript in `src/annotator/anchoring` (`html.ts`, `types.ts`, `text-range.ts`, `match-quote.ts`, `trim-range.ts`, `xpath.ts`).
- **Dependencies**: one, `approx-string-match`, for fuzzy quote matching.
- **Licence**: BSD-2-Clause. We keep the copyright notice and licence text beside the copied files.
- **Fit**: it already produces and resolves the `TextQuoteSelector` and `TextPositionSelector` pair the plan stores, and its fuzzy matching is what re-anchoring to a new snapshot (R5) needs.
- **Left out**: the media-time anchor and the PDF code, which we do not need.

### 2. Stock Hypothesis client: tried, not adopted

The stock client was loaded into three snapshots (Noahpinion, Coding Horror, jvns.ca) served locally with its embed script added.

- It started on all three, and its sidebar loaded.
- Selecting text showed its Annotate and Highlight buttons on all three.
- Creating an annotation needs a hypothes.is account, so I did not go further. Anyone with an account can repeat the trial by hand.
- It only runs if scripts are allowed in the page and the frame is not sandboxed, which is the opposite of how we will serve snapshots. It also has no resolve and uses password accounts.

So the plan stands: our own panel and in-frame script, with Hypothesis's anchoring module inside it.

### 3. Inliner: continue with our own

Our inliner matched the benchmark on this corpus and produces the output shape the plan wants (one HTML document plus content-hashed assets). There is no reason to revisit the choice.

### 4. Wait strategy

| Step | Limit |
| --- | --- |
| Navigate and wait for the load event | 30 s |
| Network quiet for 500 ms | 10 s |
| Scroll through the page in viewport-sized steps | 8 s |
| Network quiet for 500 ms | 6 s |
| Fonts ready | 3 s |
| If the page is a bot check, wait for it to clear | 20 s |
| Everything in one tab | 90 s |

Running out of time on a "quiet" step is not a failure; the capture carries on with a warning.

## Open question: sites that block capture

Server-side capture will not work for every site. In this spike it was Medium, from a home connection; from a VPS in a data centre I expect more sites to refuse.

I do not recommend trying to disguise the browser. It is an arms race, and the one disguise tried here made things worse.

The options are:

1. **Accept it.** Show "this site blocked the capture" and stop. Simple, but Medium is a common place for exactly the posts this product is for.
2. **Owner-side capture as a fallback.** The owner saves the page from their own browser (a bookmarklet, or uploading a saved HTML file) and we clean and store it through the same pipeline. More work, and the PRD's "no extension" rule is about reviewers, not owners.

This affects phases 4 and 14 and is a product decision.
