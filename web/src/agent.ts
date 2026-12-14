// Runs inside the snapshot frame. It is the only script the frame's policy
// allows. The frame cannot navigate or reach the app, so anything that needs
// the outside world is asked of the review screen with a message.

import type { AgentMessage } from "./messages";

function send(message: AgentMessage): void {
  // The parent's origin is not known here; the messages hold nothing secret.
  window.parent.postMessage(message, "*");
}

function reportHeight(): void {
  const height = Math.max(document.documentElement.scrollHeight, document.body?.scrollHeight ?? 0);
  send({ type: "height", height });
}

// The review screen sizes the frame to the page, so the two scroll as one.
new ResizeObserver(reportHeight).observe(document.documentElement);
window.addEventListener("load", reportHeight);
reportHeight();

// Links would navigate the frame away from the snapshot. Open them in a new
// tab instead, through the review screen.
document.addEventListener(
  "click",
  (event) => {
    const target = event.target;
    const link = target instanceof Element ? target.closest("a[href], area[href]") : null;
    if (!link) return;
    event.preventDefault();
    const href = link.getAttribute("href") ?? "";
    if (href.startsWith("#")) {
      document.getElementById(decodeURIComponent(href.slice(1)))?.scrollIntoView();
      return;
    }
    send({ type: "open-link", url: (link as HTMLAnchorElement).href });
  },
  true,
);

document.addEventListener("submit", (event) => event.preventDefault(), true);
