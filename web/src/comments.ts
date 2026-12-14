// The comment panel of a live review: the threads beside the page, the
// button that appears on a selection, and the form to write a comment.
//
// The page itself is in a sandboxed frame this code cannot see into. The
// script inside the frame says where things are; this code draws around it.

import { isRecord, parseTarget } from "./messages";
import type { Anchor, HostMessage, Target } from "./messages";

type Comment = {
  id: string;
  author: { id: string; name: string };
  body: string;
  created_at: string;
};

type Thread = {
  id: string;
  target: Target;
  status: string;
  created_at: string;
  comments: Comment[];
};

type Draft = { target: Target; top: number };

/** Space left between two cards in the panel, in pixels. */
const GAP = 8;
const DRAFT_ID = "draft";

export function startComments(frame: HTMLIFrameElement, reviewId: string, snapshotId: string): void {
  const page = mustFind("page");
  const panel = mustFind("panel");
  const list = mustFind("threads");
  const button = mustFind("comment-button") as HTMLButtonElement;
  const toggle = mustFind("panel-toggle") as HTMLButtonElement;
  const count = mustFind("thread-count");
  const narrow = window.matchMedia("(max-width: 899px)");

  let threads: Thread[] = [];
  let loaded = false;
  let agentReady = false;
  const anchors = new Map<string, Anchor>();
  let focused: string | null = null;
  let selection: Draft | null = null;
  let draft: Draft | null = null;
  const cards = new Map<string, HTMLElement>();

  function post(message: HostMessage): void {
    // The frame is sandboxed, so its origin has no name to address. Only
    // thread ids and passages of the page itself are sent, never comments.
    frame.contentWindow?.postMessage(message, "*");
  }

  function sendThreads(): void {
    if (!agentReady || !loaded) return;
    post({ type: "threads", threads: threads.map(({ id, target }) => ({ id, target })) });
    post({ type: "focus", id: focused });
  }

  // ---- Drawing ---------------------------------------------------------

  function render(): void {
    const wanted = new Set(threads.map((thread) => thread.id));
    for (const [id, card] of cards) {
      if (id !== DRAFT_ID && !wanted.has(id)) {
        card.remove();
        cards.delete(id);
      }
    }
    for (const thread of threads) {
      if (!cards.has(thread.id)) {
        const card = threadCard(thread);
        cards.set(thread.id, card);
        list.append(card);
      }
    }
    for (const thread of threads) {
      const card = cards.get(thread.id);
      const anchor = anchors.get(thread.id);
      if (!card) continue;
      card.classList.toggle("focused", thread.id === focused);
      // Until the frame has reported, a thread is neither found nor lost.
      card.dataset["anchored"] = anchor ? String(anchor.found) : "pending";
      card.dataset["anchorTop"] = anchor?.found ? String(Math.round(anchor.top)) : "";
    }
    count.textContent = String(threads.length);
    mustFind("panel-empty").hidden = threads.length > 0 || draft !== null || !loaded;
    layout();
  }

  /**
   * Puts each card level with its passage. Cards never overlap: one that
   * would is pushed down, except that the card in use (being written, or
   * focused) gets its exact place and its neighbours make room.
   */
  function layout(): void {
    type Item = { id: string; card: HTMLElement; ideal: number };
    const items: Item[] = [];
    for (const [id, card] of cards) {
      const anchor = anchors.get(id);
      // Threads whose passage was not found go first, at the top.
      const ideal = id === DRAFT_ID ? (draft?.top ?? 0) : anchor?.found ? anchor.top : 0;
      items.push({ id, card, ideal });
    }
    const createdAt = (id: string): string => threads.find((thread) => thread.id === id)?.created_at ?? "";
    items.sort((a, b) => a.ideal - b.ideal || createdAt(a.id).localeCompare(createdAt(b.id)));

    // Keep the cards in reading order in the document as well.
    items.forEach(({ card }, index) => {
      if (list.children[index] !== card) list.insertBefore(card, list.children[index] ?? null);
    });

    if (narrow.matches) {
      for (const { card } of items) card.style.top = "";
      list.style.minHeight = "";
      return;
    }

    const heights = items.map(({ card }) => card.offsetHeight);
    const tops = items.map(({ ideal }) => ideal);
    const pinned = items.findIndex(({ id }) => id === (draft ? DRAFT_ID : focused));
    for (let i = pinned - 1; i >= 0; i--) {
      tops[i] = Math.min(tops[i]!, tops[i + 1]! - heights[i]! - GAP);
    }
    // Nothing may go above the top of the panel; from there, push down.
    tops[0] = Math.max(tops[0] ?? 0, 0);
    for (let i = 1; i < items.length; i++) {
      tops[i] = Math.max(tops[i]!, tops[i - 1]! + heights[i - 1]! + GAP);
    }
    items.forEach(({ card }, index) => {
      card.style.top = `${Math.round(tops[index]!)}px`;
    });
    const last = items.length - 1;
    list.style.minHeight = last >= 0 ? `${Math.round(tops[last]! + heights[last]! + GAP)}px` : "";
  }

  function threadCard(thread: Thread): HTMLElement {
    const card = element("article", "thread");
    card.dataset["threadId"] = thread.id;
    card.tabIndex = 0;

    const quote = element("blockquote", "quote");
    quote.textContent = thread.target.selector[0].exact;
    const lost = element("p", "lost");
    lost.textContent = "This passage could not be found on the page.";
    card.append(quote, lost);

    for (const comment of thread.comments) {
      const block = element("div", "comment");
      const meta = element("p", "meta");
      const author = element("strong");
      author.textContent = comment.author.name;
      const time = document.createElement("time");
      time.dateTime = comment.created_at;
      time.textContent = formatTime(comment.created_at);
      meta.append(author, " ", time);
      const body = element("p", "body");
      body.textContent = comment.body; // text, never HTML
      block.append(meta, body);
      card.append(block);
    }

    const choose = (): void => focus(thread.id, true);
    card.addEventListener("click", choose);
    card.addEventListener("keydown", (event) => {
      if (event.key === "Enter" && event.target === card) choose();
    });
    return card;
  }

  // ---- Focus -----------------------------------------------------------

  /** Marks a thread as the one in use, on the page and in the panel. */
  function focus(id: string | null, scrollToPassage: boolean): void {
    focused = id;
    post({ type: "focus", id });
    render();
    if (!id) return;

    const anchor = anchors.get(id);
    if (scrollToPassage) {
      if (narrow.matches) setPanelOpen(false);
      if (anchor?.found) {
        const top = frame.getBoundingClientRect().top + window.scrollY + anchor.top;
        window.scrollTo({ top: Math.max(top - window.innerHeight / 3, 0), behavior: "smooth" });
      }
    } else {
      if (narrow.matches) setPanelOpen(true);
      cards.get(id)?.scrollIntoView({ block: "nearest", behavior: "smooth" });
    }
  }

  function setPanelOpen(open: boolean): void {
    panel.classList.toggle("open", open);
    toggle.setAttribute("aria-expanded", String(open));
  }

  toggle.addEventListener("click", () => setPanelOpen(!panel.classList.contains("open")));
  mustFind("panel-close").addEventListener("click", () => setPanelOpen(false));

  // ---- Writing a comment -------------------------------------------------

  let selectionEnd = { x: 0, y: 0 };

  function showButton(): void {
    if (!selection) {
      button.hidden = true;
      return;
    }
    button.hidden = false;
    const left = Math.min(Math.max(selectionEnd.x - button.offsetWidth, 4), page.clientWidth - button.offsetWidth - 4);
    button.style.left = `${Math.round(left)}px`;
    button.style.top = `${Math.round(selectionEnd.y + 6)}px`;
  }

  // Keep the press from moving focus, which on some browsers would drop the
  // selection before the click arrives.
  button.addEventListener("mousedown", (event) => event.preventDefault());
  button.addEventListener("click", () => {
    if (selection) startDraft(selection);
  });

  function startDraft(from: Draft): void {
    endDraft();
    draft = from;
    selection = null;
    showButton();
    post({ type: "draft", target: from.target });

    const form = document.createElement("form");
    form.className = "thread composer";
    const quote = element("blockquote", "quote");
    quote.textContent = from.target.selector[0].exact;
    const label = element("label", "visually-hidden");
    label.textContent = "Comment";
    const text = document.createElement("textarea");
    text.id = "comment-text";
    text.rows = 3;
    text.maxLength = 10_000;
    text.required = true;
    text.placeholder = "Write a comment";
    (label as HTMLLabelElement).htmlFor = text.id;
    const problem = element("p", "error");
    problem.setAttribute("role", "alert");
    problem.hidden = true;
    const actions = element("div", "actions");
    const submit = document.createElement("button");
    submit.id = "comment-submit";
    submit.textContent = "Comment";
    const cancel = document.createElement("button");
    cancel.type = "button";
    cancel.className = "secondary";
    cancel.textContent = "Cancel";
    actions.append(submit, cancel);
    form.append(quote, label, text, problem, actions);

    cancel.addEventListener("click", () => {
      endDraft();
      render();
    });
    form.addEventListener("keydown", (event) => {
      if (event.key === "Escape") cancel.click();
      if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) form.requestSubmit();
    });
    form.addEventListener("submit", (event) => {
      event.preventDefault();
      submit.disabled = true;
      problem.hidden = true;
      void createThread(from.target, text.value).then((result) => {
        if (typeof result === "string") {
          problem.textContent = result;
          problem.hidden = false;
          submit.disabled = false;
          layout();
          return;
        }
        threads.push(result);
        endDraft();
        sendThreads();
        focus(result.id, false);
      });
    });

    cards.set(DRAFT_ID, form);
    list.append(form);
    if (narrow.matches) setPanelOpen(true);
    render();
    text.focus({ preventScroll: !narrow.matches });
  }

  function endDraft(): void {
    if (!draft) return;
    draft = null;
    cards.get(DRAFT_ID)?.remove();
    cards.delete(DRAFT_ID);
    post({ type: "draft", target: null });
  }

  /** Saves a new thread. Returns it, or a sentence saying what went wrong. */
  async function createThread(target: Target, body: string): Promise<Thread | string> {
    try {
      const response = await fetch(`/api/reviews/${reviewId}/threads`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ snapshot_id: snapshotId, target, body }),
      });
      const result = (await response.json()) as unknown;
      if (response.ok) return result as Thread;
      if (isRecord(result) && typeof result["error"] === "string") return result["error"];
    } catch {
      // Fall through to the general message.
    }
    return "The comment could not be saved. Check your connection and try again.";
  }

  // ---- Messages from the frame -----------------------------------------

  window.addEventListener("message", (event: MessageEvent<unknown>) => {
    // The frame's origin is opaque and cannot be checked by name. Accept
    // only messages from that exact frame's window, and check every field:
    // the page inside is not trusted.
    if (event.source !== frame.contentWindow) return;
    const message = event.data;
    if (!isRecord(message)) return;

    switch (message["type"]) {
      case "ready":
        agentReady = true;
        sendThreads();
        break;
      case "anchors": {
        if (!Array.isArray(message["anchors"])) return;
        anchors.clear();
        for (const item of message["anchors"] as unknown[]) {
          if (!isRecord(item) || typeof item["id"] !== "string") continue;
          const top = typeof item["top"] === "number" && Number.isFinite(item["top"]) ? item["top"] : 0;
          anchors.set(item["id"], { id: item["id"], found: item["found"] === true, top: Math.max(top, 0) });
        }
        render();
        break;
      }
      case "selection": {
        const target = parseTarget(message["target"]);
        const numbers = [message["top"], message["endX"], message["endY"]];
        if (!target || !numbers.every((n) => typeof n === "number" && Number.isFinite(n))) {
          selection = null;
        } else {
          const [top, endX, endY] = numbers as [number, number, number];
          selection = { target, top: Math.max(top, 0) };
          selectionEnd = { x: endX, y: endY };
        }
        showButton();
        break;
      }
      case "highlight-click":
        if (typeof message["id"] === "string") {
          if (cards.has(message["id"])) focus(message["id"], false);
        } else if (focused) {
          focus(null, false);
        }
        break;
    }
  });

  narrow.addEventListener("change", () => {
    setPanelOpen(false);
    layout();
  });
  window.addEventListener("resize", layout);

  // ---- Start -----------------------------------------------------------

  void (async () => {
    try {
      const response = await fetch(`/api/reviews/${reviewId}/threads`);
      if (!response.ok) throw new Error(`status ${response.status}`);
      const body = (await response.json()) as { threads: Thread[] };
      threads = body.threads;
      loaded = true;
      panel.dataset["loaded"] = "true";
      render();
      sendThreads();
    } catch {
      const problem = mustFind("panel-empty");
      problem.textContent = "The comments could not be loaded. Reload the page to try again.";
      problem.hidden = false;
    }
  })();
}

function mustFind(id: string): HTMLElement {
  const found = document.getElementById(id);
  if (!found) throw new Error(`the page has no #${id}`);
  return found;
}

function element(tag: string, className = ""): HTMLElement {
  const created = document.createElement(tag);
  if (className) created.className = className;
  return created;
}

function formatTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}
