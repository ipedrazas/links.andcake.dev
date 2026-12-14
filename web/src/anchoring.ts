// Turning a selection into a target that can be stored, and finding a
// stored target on the page again. The work is done by code from
// Hypothesis; this file decides how its pieces are used.

import type { Target } from "./messages";
import { TextPositionAnchor, TextQuoteAnchor } from "./vendor/hypothesis/anchors";
import { renderedTextFromRange } from "./vendor/hypothesis/rendered-text";

/**
 * How alike a passage found by searching must be to the stored quote and
 * its surroundings, from 0 to 1. The search tolerates differences, which is
 * what lets a comment follow its passage onto a re-captured page, but a
 * poor match would put a highlight on text the comment is not about, and
 * that is worse than saying the passage was not found.
 */
const MIN_SCORE = 0.7;

/** Describes the selected range. Returns null if it holds no text. */
export function describe(root: Element, range: Range): Target | null {
  try {
    const position = TextPositionAnchor.fromRange(root, range).toSelector();
    const quote = TextQuoteAnchor.fromRange(root, range).toSelector();
    if (quote.exact.trim() === "" || position.end <= position.start) return null;
    return { selector: [{ ...quote }, { ...position }] };
  } catch {
    return null; // the range has no text in it
  }
}

/** Finds a target's passage on the page. Returns null if it is not there. */
export function locate(root: Element, target: Target): Range | null {
  const [quote, position] = target.selector;

  // The stored offsets are exact for the page they were made on, so try
  // them first and keep the result if the text there is the quoted text.
  try {
    const range = TextPositionAnchor.fromSelector(root, position).toRange();
    if (renderedTextFromRange(range) === quote.exact) return range;
  } catch {
    // The offsets do not fit this page.
  }

  // Otherwise look for the quote, preferring a match near where it was. The
  // passage counts as found if the text is exactly the quote, wherever it
  // is, or if it and its surroundings are close enough to what was stored.
  try {
    const { anchor, score } = TextQuoteAnchor.fromSelector(root, quote).toMatch({ hint: position.start });
    const range = anchor.toRange();
    if (score >= MIN_SCORE || renderedTextFromRange(range) === quote.exact) return range;
  } catch {
    // The quote is not on this page.
  }
  return null;
}
