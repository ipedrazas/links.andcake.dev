// The review screen. While the page is being captured it waits for the
// result; once the snapshot is shown it sizes the frame and opens links.

import { startComments } from "./comments";
import { isRecord } from "./messages";

const root = document.getElementById("review");
if (root) {
  const status = root.dataset["status"] ?? "";
  const reviewId = root.dataset["reviewId"] ?? "";
  if (status === "pending" || status === "capturing") {
    void waitForCapture(reviewId);
  }
}

const frame = document.getElementById("snapshot");
if (frame instanceof HTMLIFrameElement) {
  listenToSnapshot(frame);
  // Comments exist only once the owner has accepted the snapshot.
  if (root?.dataset["live"] === "true") {
    startComments(frame, {
      reviewId: root.dataset["reviewId"] ?? "",
      snapshotId: root.dataset["snapshotId"] ?? "",
      userId: root.dataset["userId"] ?? "",
      ownerId: root.dataset["ownerId"] ?? "",
    });
  }
}

/** Reloads the page when the capture finishes, one way or the other. */
async function waitForCapture(reviewId: string): Promise<void> {
  for (;;) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
    try {
      const response = await fetch(`/api/reviews/${reviewId}/snapshot`);
      if (!response.ok) continue;
      const body = (await response.json()) as { status: string };
      if (body.status === "ready" || body.status === "failed") {
        location.reload();
        return;
      }
    } catch {
      // Offline or the server is restarting; keep trying.
    }
  }
}

/**
 * Handles messages from the script inside the snapshot frame. The frame is
 * sandboxed, so its origin is opaque and cannot be checked by name; instead
 * only messages from that exact frame's window are accepted, and every
 * field is validated, because the page inside is not trusted.
 */
function listenToSnapshot(frame: HTMLIFrameElement): void {
  window.addEventListener("message", (event: MessageEvent<unknown>) => {
    if (event.source !== frame.contentWindow) return;
    const message = event.data;
    if (!isRecord(message)) return;

    if (message["type"] === "height" && typeof message["height"] === "number") {
      const height = Math.min(Math.max(Math.ceil(message["height"]), 200), 200_000);
      frame.style.height = `${height}px`;
      frame.dataset["sized"] = "true";
    } else if (message["type"] === "open-link" && typeof message["url"] === "string") {
      openExternal(message["url"]);
    }
  });
}

function openExternal(raw: string): void {
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return;
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") return;
  window.open(url.href, "_blank", "noopener,noreferrer");
}
