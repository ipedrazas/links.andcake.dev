// Messages between the review screen and the script inside a snapshot
// frame. Neither side trusts the other's messages: each checks who sent a
// message and the shape of what it holds.

/**
 * Which passage a thread is about: a W3C Web Annotation target holding the
 * text itself and its offsets in the page's text.
 */
export type Target = {
  selector: [TextQuoteSelector, TextPositionSelector];
};

export type TextQuoteSelector = {
  type: "TextQuoteSelector";
  exact: string;
  prefix?: string;
  suffix?: string;
};

export type TextPositionSelector = {
  type: "TextPositionSelector";
  start: number;
  end: number;
};

/** Where a thread's passage is on the page, in pixels from the page's top. */
export type Anchor = { id: string; found: boolean; top: number };

/** From the script in the frame to the review screen. */
export type AgentMessage =
  | { type: "height"; height: number }
  | { type: "open-link"; url: string }
  /** The script is running and wants the threads. */
  | { type: "ready" }
  /** Where each thread's passage is; sent again whenever the page reflows. */
  | { type: "anchors"; anchors: Anchor[] }
  /** The reader selected text (or, with no target, stopped selecting). */
  | { type: "selection"; target: Target | null; top: number; endX: number; endY: number }
  /** The reader clicked a highlight (or, with no id, somewhere else). */
  | { type: "highlight-click"; id: string | null };

/** From the review screen to the script in the frame. */
export type HostMessage =
  | { type: "threads"; threads: { id: string; target: Target; resolved: boolean }[] }
  | { type: "focus"; id: string | null }
  /** The passage a comment is being written about, shown while writing. */
  | { type: "draft"; target: Target | null };

const MAX_QUOTE = 10_000;
const MAX_CONTEXT = 200;

/** Checks that a value received in a message is a well-formed target. */
export function parseTarget(value: unknown): Target | null {
  if (!isRecord(value) || !Array.isArray(value["selector"]) || value["selector"].length !== 2) return null;
  const [quote, position] = value["selector"] as unknown[];
  if (!isRecord(quote) || !isRecord(position)) return null;
  if (quote["type"] !== "TextQuoteSelector" || position["type"] !== "TextPositionSelector") return null;

  const { exact, prefix = "", suffix = "" } = quote;
  const { start, end } = position;
  if (typeof exact !== "string" || exact.length === 0 || exact.length > MAX_QUOTE * 2) return null;
  if (typeof prefix !== "string" || typeof suffix !== "string") return null;
  if (prefix.length > MAX_CONTEXT || suffix.length > MAX_CONTEXT) return null;
  if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end)) return null;
  if ((start as number) < 0 || (end as number) <= (start as number)) return null;

  return {
    selector: [
      { type: "TextQuoteSelector", exact, prefix, suffix },
      { type: "TextPositionSelector", start: start as number, end: end as number },
    ],
  };
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}
