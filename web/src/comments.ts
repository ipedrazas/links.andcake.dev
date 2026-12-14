// The comment panel of a live review: the threads beside the page, the
// button that appears on a selection, and the form to write a comment.
//
// The page itself is in a sandboxed frame this code cannot see into. The
// script inside the frame says where things are; this code draws around it.

import { isRecord, parseTarget } from "./messages";
import type { Anchor, HostMessage, Target } from "./messages";

type Comment = {
  id: string;
  /** Absent on the placeholder of a deleted comment. */
  author?: { id: string; name: string };
  body: string;
  created_at: string;
  edited_at?: string;
  deleted?: boolean;
};

type Thread = {
  id: string;
  author_id: string;
  target: Target;
  status: string;
  resolved?: { by: { id: string; name: string }; at: string };
  created_at: string;
  comments: Comment[];
};

type Draft = { target: Target; top: number };

/** What a change to a thread came to: the thread as it now stands (null if it is gone), or what went wrong. */
type Outcome = { thread: Thread | null } | { error: string };

export type Session = { reviewId: string; snapshotId: string; userId: string; ownerId: string };

/** Space left between two cards in the panel, in pixels. */
const GAP = 8;
const DRAFT_ID = "draft";

export function startComments(frame: HTMLIFrameElement, { reviewId, snapshotId, userId, ownerId }: Session): void {
  const page = mustFind("page");
  const panel = mustFind("panel");
  const list = mustFind("threads");
  const button = mustFind("comment-button") as HTMLButtonElement;
  const toggle = mustFind("panel-toggle") as HTMLButtonElement;
  const count = mustFind("thread-count");
  const showResolved = mustFind("show-resolved") as HTMLInputElement;
  const narrow = window.matchMedia("(max-width: 899px)");

  let threads: Thread[] = [];
  let loaded = false;
  let agentReady = false;
  const anchors = new Map<string, Anchor>();
  let focused: string | null = null;
  let selection: Draft | null = null;
  let draft: Draft | null = null;
  const cards = new Map<string, HTMLElement>();
  // Cards change height as forms in them open and close.
  const resized = new ResizeObserver(() => layout());

  function post(message: HostMessage): void {
    // The frame is sandboxed, so its origin has no name to address. Only
    // thread ids and passages of the page itself are sent, never comments.
    frame.contentWindow?.postMessage(message, "*");
  }

  function sendThreads(): void {
    if (!agentReady || !loaded) return;
    post({
      type: "threads",
      threads: shown().map((thread) => ({ id: thread.id, target: thread.target, resolved: isResolved(thread) })),
    });
    post({ type: "focus", id: focused });
  }

  // ---- Drawing ---------------------------------------------------------

  /** The threads on show: the open ones and, if asked for, the resolved. */
  function shown(): Thread[] {
    return threads.filter((thread) => showResolved.checked || !isResolved(thread));
  }

  function render(): void {
    const visible = shown();
    const wanted = new Set(visible.map((thread) => thread.id));
    for (const [id, card] of cards) {
      if (id !== DRAFT_ID && !wanted.has(id)) {
        card.remove();
        cards.delete(id);
      }
    }
    for (const thread of visible) {
      if (!cards.has(thread.id)) {
        const card = threadCard(thread);
        resized.observe(card);
        cards.set(thread.id, card);
        list.append(card);
      }
    }
    for (const thread of visible) {
      const card = cards.get(thread.id);
      const anchor = anchors.get(thread.id);
      if (!card) continue;
      card.classList.toggle("focused", thread.id === focused);
      // Until the frame has reported, a thread is neither found nor lost.
      card.dataset["anchored"] = anchor ? String(anchor.found) : "pending";
      card.dataset["anchorTop"] = anchor?.found ? String(Math.round(anchor.top)) : "";
    }
    const resolved = threads.filter(isResolved).length;
    count.textContent = String(threads.length - resolved);
    mustFind("resolved-count").textContent = String(resolved);
    mustFind("resolved-toggle").hidden = resolved === 0;
    mustFind("panel-empty").hidden = visible.length > 0 || draft !== null || !loaded;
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
    // Anything above the list in the panel pushes the list down the page.
    const offset = narrow.matches ? 0 : list.getBoundingClientRect().top - frame.getBoundingClientRect().top;
    for (const [id, card] of cards) {
      const anchor = anchors.get(id);
      // Threads whose passage was not found go first, at the top.
      const top = id === DRAFT_ID ? (draft?.top ?? 0) : anchor?.found ? anchor.top : 0;
      const ideal = Math.max(top - offset, 0);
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

    const resolved = isResolved(thread);
    card.classList.toggle("resolved", resolved);
    if (thread.resolved) {
      const note = element("p", "resolution");
      note.textContent = `Resolved by ${thread.resolved.by.name} · ${formatTime(thread.resolved.at)}`;
      card.append(note);
    }

    for (const comment of thread.comments) card.append(commentBlock(thread.id, comment));

    const reply = linkButton("Reply", "reply-open");
    reply.addEventListener("click", () => {
      if (focused !== thread.id) focus(thread.id, false);
      const form = textForm({
        label: "Reply",
        submit: "Reply",
        save: (text) => change(thread.id, "POST", `/api/threads/${thread.id}/comments`, { body: text }),
        close: () => form.replaceWith(reply),
      });
      form.classList.add("reply");
      reply.replaceWith(form);
      form.querySelector("textarea")?.focus({ preventScroll: true });
    });
    const foot = element("div", "thread-actions");
    // A resolved thread is settled: it takes no replies until reopened.
    if (!resolved) foot.append(reply);
    // The server decides who may; this only hides a control it would refuse.
    if (userId === thread.author_id || userId === ownerId) {
      const settle = linkButton(resolved ? "Reopen" : "Resolve", resolved ? "reopen" : "resolve");
      const problem = element("p", "error");
      problem.setAttribute("role", "alert");
      problem.hidden = true;
      settle.addEventListener("click", () => {
        settle.disabled = true;
        const action = resolved ? "reopen" : "resolve";
        void change(thread.id, "POST", `/api/threads/${thread.id}/${action}`).then((failure) => {
          if (failure === null) return;
          problem.textContent = failure;
          problem.hidden = false;
          settle.disabled = false;
        });
      });
      foot.append(settle, problem);
    }
    card.append(foot);

    const choose = (): void => focus(thread.id, true);
    card.addEventListener("click", (event) => {
      // Using a control in the card is not asking to go to the passage.
      if (event.target instanceof Element && event.target.closest("button, textarea, form")) return;
      choose();
    });
    card.addEventListener("keydown", (event) => {
      if (event.key === "Enter" && event.target === card) choose();
    });
    return card;
  }

  function commentBlock(threadId: string, comment: Comment): HTMLElement {
    const block = element("div", "comment");
    block.dataset["commentId"] = comment.id;
    const body = element("p", "body");
    if (comment.deleted || !comment.author) {
      block.classList.add("deleted");
      body.textContent = "This comment was deleted.";
      block.append(body);
      return block;
    }

    const meta = element("p", "meta");
    const author = element("strong");
    author.textContent = comment.author.name;
    const time = document.createElement("time");
    time.dateTime = comment.created_at;
    time.textContent = formatTime(comment.created_at);
    meta.append(author, " ", time);
    if (comment.edited_at) {
      const edited = element("span", "edited");
      edited.textContent = "edited";
      edited.title = formatTime(comment.edited_at);
      meta.append(" · ", edited);
    }
    body.textContent = comment.body; // text, never HTML
    block.append(meta, body);
    // The server decides who may change a comment; this only hides
    // controls that would be refused.
    if (comment.author.id !== userId) return block;

    const actions = element("div", "comment-actions");
    const edit = linkButton("Edit", "edit");
    const remove = linkButton("Delete", "delete");
    actions.append(edit, remove);
    block.append(actions);

    edit.addEventListener("click", () => {
      const form = textForm({
        label: "Edit comment",
        submit: "Save",
        value: comment.body,
        save: (text) => change(threadId, "PATCH", `/api/comments/${comment.id}`, { body: text }),
        close: () => form.replaceWith(body, actions),
      });
      body.replaceWith(form);
      actions.remove();
      form.querySelector("textarea")?.focus({ preventScroll: true });
    });

    remove.addEventListener("click", () => {
      const confirmBox = element("div", "confirm");
      const question = element("span");
      question.textContent = "Delete this comment?";
      const problem = element("p", "error");
      problem.setAttribute("role", "alert");
      problem.hidden = true;
      const yes = linkButton("Delete", "delete-confirm");
      const no = linkButton("Cancel", "delete-cancel");
      confirmBox.append(question, yes, no, problem);
      actions.replaceWith(confirmBox);
      yes.focus({ preventScroll: true });
      no.addEventListener("click", () => confirmBox.replaceWith(actions));
      yes.addEventListener("click", () => {
        yes.disabled = true;
        void change(threadId, "DELETE", `/api/comments/${comment.id}`).then((failure) => {
          if (failure === null) return;
          problem.textContent = failure;
          problem.hidden = false;
          yes.disabled = false;
        });
      });
    });
    return block;
  }

  /**
   * A small form for one piece of text. `save` resolves to null when the
   * text was saved, or to a sentence saying why it was not.
   */
  function textForm(options: {
    label: string;
    submit: string;
    value?: string;
    save: (text: string) => Promise<string | null>;
    close: () => void;
  }): HTMLFormElement {
    const form = document.createElement("form");
    form.className = "composer";
    const text = document.createElement("textarea");
    text.rows = 3;
    text.maxLength = 10_000;
    text.required = true;
    text.placeholder = options.label;
    text.setAttribute("aria-label", options.label);
    text.value = options.value ?? "";
    const problem = element("p", "error");
    problem.setAttribute("role", "alert");
    problem.hidden = true;
    const actions = element("div", "actions");
    const submit = document.createElement("button");
    submit.className = "submit";
    submit.textContent = options.submit;
    const cancel = document.createElement("button");
    cancel.type = "button";
    cancel.className = "secondary cancel";
    cancel.textContent = "Cancel";
    actions.append(submit, cancel);
    form.append(text, problem, actions);

    cancel.addEventListener("click", options.close);
    form.addEventListener("keydown", (event) => {
      if (event.key === "Escape") options.close();
      if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) form.requestSubmit();
    });
    form.addEventListener("submit", (event) => {
      event.preventDefault();
      submit.disabled = true;
      problem.hidden = true;
      void options.save(text.value).then((failure) => {
        if (failure === null) return;
        problem.textContent = failure;
        problem.hidden = false;
        submit.disabled = false;
      });
    });
    return form;
  }

  /**
   * Asks the server to change a thread and shows the result. Resolves to
   * null when it worked, or to a sentence saying what went wrong.
   */
  async function change(threadId: string, method: string, path: string, body?: unknown): Promise<string | null> {
    const outcome = await send(method, path, body);
    if ("error" in outcome) return outcome.error;
    showThread(threadId, outcome.thread);
    return null;
  }

  /** Puts a thread as the server now has it in place of the one shown, or takes it away. */
  function showThread(id: string, updated: Thread | null): void {
    const index = threads.findIndex((thread) => thread.id === id);
    if (updated && index >= 0) threads[index] = updated;
    else if (updated) threads.push(updated);
    else if (index >= 0) threads.splice(index, 1);

    cards.get(id)?.remove();
    cards.delete(id);
    if (!shown().some((thread) => thread.id === id)) {
      anchors.delete(id);
      if (focused === id) focused = null;
    }
    sendThreads(); // the highlight may have gone, or changed its look
    render();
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

  showResolved.addEventListener("change", () => {
    if (focused && !shown().some((thread) => thread.id === focused)) focused = null;
    sendThreads();
    render();
  });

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

    const form = textForm({
      label: "Write a comment",
      submit: "Comment",
      save: async (text) => {
        const outcome = await send("POST", `/api/reviews/${reviewId}/threads`, {
          snapshot_id: snapshotId,
          target: from.target,
          body: text,
        });
        if ("error" in outcome) return outcome.error;
        endDraft();
        if (outcome.thread) {
          threads.push(outcome.thread);
          sendThreads();
          focus(outcome.thread.id, false);
        }
        return null;
      },
      close: () => {
        endDraft();
        render();
      },
    });
    form.classList.add("thread");
    const quote = element("blockquote", "quote");
    quote.textContent = from.target.selector[0].exact;
    form.prepend(quote);
    const text = form.querySelector("textarea")!;
    text.id = "comment-text";
    form.querySelector(".submit")!.id = "comment-submit";

    resized.observe(form);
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

  /** Sends a change to the server. */
  async function send(method: string, path: string, body?: unknown): Promise<Outcome> {
    try {
      const response = await fetch(path, {
        method,
        ...(body === undefined ? {} : { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }),
      });
      if (response.status === 204) return { thread: null };
      const result = (await response.json()) as unknown;
      if (response.ok) return { thread: result as Thread };
      if (isRecord(result) && typeof result["error"] === "string") return { error: result["error"] };
    } catch {
      // Fall through to the general message.
    }
    return { error: "That could not be saved. Check your connection and try again." };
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

function isResolved(thread: Thread): boolean {
  return thread.status === "resolved";
}

function linkButton(label: string, className: string): HTMLButtonElement {
  const button = document.createElement("button");
  button.type = "button";
  button.className = `link ${className}`;
  button.textContent = label;
  return button;
}

function formatTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}
