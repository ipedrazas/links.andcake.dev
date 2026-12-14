// Runs inside the snapshot frame. It is the only script the frame's policy
// allows. The frame cannot navigate or reach the app, so anything that needs
// the outside world is asked of the review screen with a message.
//
// It never changes the page's text: highlights are drawn with the CSS
// Custom Highlight API rather than by wrapping passages in elements, so the
// text stays exactly as captured and stored positions keep their meaning.

import { describe, locate } from "./anchoring";
import { isRecord, parseTarget } from "./messages";
import type { AgentMessage, Anchor, Target } from "./messages";

function send(message: AgentMessage): void {
  // The parent's origin is not known here. The frame's policy only lets the
  // app embed it, and the messages hold nothing the page does not.
  window.parent.postMessage(message, "*");
}

// ---- Size --------------------------------------------------------------

function reportHeight(): void {
  const height = Math.max(document.documentElement.scrollHeight, document.body?.scrollHeight ?? 0);
  send({ type: "height", height });
}

// The review screen sizes the frame to the page, so the two scroll as one.
// When the page reflows, passages move too.
new ResizeObserver(() => {
  reportHeight();
  reportAnchors();
}).observe(document.documentElement);
window.addEventListener("load", () => {
  reportHeight();
  reportAnchors();
});
reportHeight();

// ---- Highlights --------------------------------------------------------

type Located = { id: string; range: Range | null; resolved: boolean };

let threads: Located[] = [];
let focused: string | null = null;
let draft: Range | null = null;

const canHighlight = typeof Highlight !== "undefined" && "highlights" in CSS;

// A style sheet in the head adds no text to the body, so it does not move
// any stored position.
const style = document.createElement("style");
style.textContent = `
  ::highlight(sc-resolved) { background-color: rgba(128, 128, 128, 0.22); color: inherit; }
  ::highlight(sc-thread) { background-color: rgba(255, 213, 79, 0.45); color: inherit; }
  ::highlight(sc-focus) { background-color: rgba(255, 160, 0, 0.75); color: inherit; }
  ::highlight(sc-draft) { background-color: rgba(66, 133, 244, 0.35); color: inherit; }
`;
document.head.append(style);

// ---- Selecting the text of links -----------------------------------------
//
// Browsers do not start a text selection from inside a link: pressing on
// one and moving picks the link up to drag it somewhere. Pages are full of
// links and their text must be as easy to comment on as any other, so here
// a drag that starts on a link selects text.

// An attribute does not alter the page's text.
for (const link of document.querySelectorAll("a[href]")) {
  link.setAttribute("draggable", "false");
}

type Caret = { node: Node; offset: number };

/** The place in the text under a point of the window. */
function caretAt(x: number, y: number): Caret | null {
  if ("caretPositionFromPoint" in document) {
    const position = document.caretPositionFromPoint(x, y);
    return position ? { node: position.offsetNode, offset: position.offset } : null;
  }
  // Older Chrome and Safari.
  const range = (document as Document).caretRangeFromPoint(x, y);
  return range ? { node: range.startContainer, offset: range.startOffset } : null;
}

let pressed: { caret: Caret; x: number; y: number } | null = null;

document.addEventListener("mousedown", (event) => {
  pressed = null;
  if (event.button !== 0 || !(event.target instanceof Element) || !event.target.closest("a[href]")) return;
  const caret = caretAt(event.clientX, event.clientY);
  if (caret) pressed = { caret, x: event.clientX, y: event.clientY };
});

/** Stretches the selection from where the link was pressed to the pointer. */
function selectTo(event: MouseEvent): void {
  if (!pressed) return;
  // A press that barely moves is a click on the link, not a selection.
  if (Math.hypot(event.clientX - pressed.x, event.clientY - pressed.y) < 4) return;
  const caret = caretAt(event.clientX, event.clientY);
  if (!caret) return;
  window.getSelection()?.setBaseAndExtent(pressed.caret.node, pressed.caret.offset, caret.node, caret.offset);
  event.preventDefault();
}

document.addEventListener("mousemove", (event) => {
  if ((event.buttons & 1) === 0) pressed = null;
  selectTo(event);
});

document.addEventListener("mouseup", (event) => {
  selectTo(event);
  pressed = null;
});

// Once some text is selected, the browser would take further movement as
// dragging that text away.
document.addEventListener("dragstart", (event) => {
  if (pressed) event.preventDefault();
});

function paint(): void {
  if (!canHighlight) return;
  const settled = new Highlight();
  const all = new Highlight();
  all.priority = 1;
  const focus = new Highlight();
  focus.priority = 2;
  for (const { id, range, resolved } of threads) {
    if (range) (id === focused ? focus : resolved ? settled : all).add(range);
  }
  const drafting = new Highlight();
  drafting.priority = 3;
  if (draft) drafting.add(draft);
  CSS.highlights.set("sc-resolved", settled);
  CSS.highlights.set("sc-thread", all);
  CSS.highlights.set("sc-focus", focus);
  CSS.highlights.set("sc-draft", drafting);
}

function pageTop(range: Range): number {
  return range.getBoundingClientRect().top + window.scrollY;
}

function reportAnchors(): void {
  const anchors: Anchor[] = threads.map(({ id, range }) =>
    range ? { id, found: true, top: pageTop(range) } : { id, found: false, top: 0 },
  );
  send({ type: "anchors", anchors });
}

/** The thread whose highlight is under a point, the newest if several are. */
function threadAt(x: number, y: number): string | null {
  for (let i = threads.length - 1; i >= 0; i--) {
    const located = threads[i];
    if (!located?.range) continue;
    for (const rect of located.range.getClientRects()) {
      if (x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom) return located.id;
    }
  }
  return null;
}

// ---- Messages from the review screen ------------------------------------

window.addEventListener("message", (event: MessageEvent<unknown>) => {
  if (event.source !== window.parent) return;
  const message = event.data;
  if (!isRecord(message)) return;

  if (message["type"] === "threads" && Array.isArray(message["threads"])) {
    const next: Located[] = [];
    for (const item of message["threads"] as unknown[]) {
      if (!isRecord(item) || typeof item["id"] !== "string") continue;
      const target = parseTarget(item["target"]);
      // A thread whose passage is already known keeps it; finding a passage
      // means reading the whole page's text.
      const known = threads.find((located) => located.id === item["id"]);
      const range = known ? known.range : target ? locate(document.body, target) : null;
      next.push({ id: item["id"], range, resolved: item["resolved"] === true });
    }
    threads = next;
    paint();
    reportAnchors();
  } else if (message["type"] === "focus") {
    focused = typeof message["id"] === "string" ? message["id"] : null;
    paint();
  } else if (message["type"] === "draft") {
    const target = parseTarget(message["target"]);
    draft = target ? locate(document.body, target) : null;
    if (draft) window.getSelection()?.removeAllRanges();
    paint();
  }
});

// ---- Selection ---------------------------------------------------------

let selectionTimer: number | undefined;
let selecting = false;

function currentSelection(): { target: Target; range: Range } | null {
  const selection = window.getSelection();
  if (!selection || selection.isCollapsed || selection.rangeCount === 0) return null;
  const range = selection.getRangeAt(0);
  if (!document.body.contains(range.commonAncestorContainer)) return null;
  const target = describe(document.body, range);
  return target ? { target, range } : null;
}

function reportSelection(): void {
  const current = currentSelection();
  if (!current) {
    if (selecting) send({ type: "selection", target: null, top: 0, endX: 0, endY: 0 });
    selecting = false;
    return;
  }
  selecting = true;
  // The button to comment goes at the end of the selection's last line.
  const rects = current.range.getClientRects();
  const last = rects[rects.length - 1] ?? current.range.getBoundingClientRect();
  send({
    type: "selection",
    target: current.target,
    top: pageTop(current.range),
    endX: last.right + window.scrollX,
    endY: last.bottom + window.scrollY,
  });
}

// Wait until the selection stops changing: while dragging, and on touch
// screens while the handles are moved, it changes many times a second.
document.addEventListener("selectionchange", () => {
  window.clearTimeout(selectionTimer);
  selectionTimer = window.setTimeout(reportSelection, 200);
});

// ---- Clicks ------------------------------------------------------------

document.addEventListener(
  "click",
  (event) => {
    const target = event.target;
    const link = target instanceof Element ? target.closest("a[href], area[href]") : null;
    // Links would navigate the frame away from the snapshot.
    if (link) event.preventDefault();

    // The end of a drag that selected text is not a click on anything.
    const selection = window.getSelection();
    if (selection && !selection.isCollapsed) return;

    const id = threadAt(event.clientX, event.clientY);
    send({ type: "highlight-click", id });
    if (id || !link) return;

    const href = link.getAttribute("href") ?? "";
    if (href.startsWith("#")) {
      document.getElementById(decodeURIComponent(href.slice(1)))?.scrollIntoView();
      return;
    }
    // Open it in a new tab instead, through the review screen.
    send({ type: "open-link", url: (link as HTMLAnchorElement).href });
  },
  true,
);

document.addEventListener("submit", (event) => event.preventDefault(), true);

send({ type: "ready" });
