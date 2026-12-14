// @ts-nocheck
// Adapted from Hypothesis; see README.md in this folder.
//
// This is `types.ts` from Hypothesis's anchoring module with the anchor
// types we do not use (RangeAnchor, MediaTimeAnchor) removed, the selector
// types declared here instead of imported, and `matchQuote`'s score passed
// through by `TextQuoteAnchor.toMatch`. Nothing else is changed.

import { matchQuote } from './match-quote';
import {
  renderedOffsetToRaw,
  renderedTextFromRange,
  renderedTextOf,
} from './rendered-text';
import { TextRange } from './text-range';

export type TextPositionSelector = {
  type: 'TextPositionSelector';
  start: number;
  end: number;
};

export type TextQuoteSelector = {
  type: 'TextQuoteSelector';
  exact: string;
  prefix?: string;
  suffix?: string;
};

/**
 * Converts between `TextPositionSelector` selectors and `Range` objects.
 */
export class TextPositionAnchor {
  root: Element;
  start: number;
  end: number;

  constructor(root: Element, start: number, end: number) {
    this.root = root;
    this.start = start;
    this.end = end;
  }

  static fromRange(root: Element, range: Range): TextPositionAnchor {
    const textRange = TextRange.fromRange(range).relativeTo(root);
    return new TextPositionAnchor(
      root,
      textRange.start.offset,
      textRange.end.offset,
    );
  }

  static fromSelector(
    root: Element,
    selector: TextPositionSelector,
  ): TextPositionAnchor {
    return new TextPositionAnchor(root, selector.start, selector.end);
  }

  toSelector(): TextPositionSelector {
    return {
      type: 'TextPositionSelector',
      start: this.start,
      end: this.end,
    };
  }

  toRange(): Range {
    return TextRange.fromOffsets(this.root, this.start, this.end).toRange();
  }
}

type QuoteMatchOptions = {
  /** Expected position of match in text. See `matchQuote`. */
  hint?: number;
};

export type TextQuoteAnchorContext = {
  prefix?: string;
  suffix?: string;
};

/**
 * Converts between `TextQuoteSelector` selectors and `Range` objects.
 */
export class TextQuoteAnchor {
  root: Element;
  exact: string;
  context: TextQuoteAnchorContext;

  /**
   * @param root - A root element from which to anchor.
   */
  constructor(
    root: Element,
    exact: string,
    context: TextQuoteAnchorContext = {},
  ) {
    this.root = root;
    this.exact = exact;
    this.context = context;
  }

  /**
   * Create a `TextQuoteAnchor` from a range.
   *
   * Will throw if `range` does not contain any text nodes.
   */
  static fromRange(root: Element, range: Range): TextQuoteAnchor {
    // Store the quote with each `<br>` substituted by a space, so that
    // selections spanning a line break aren't run-together as "foobar"
    // for `<p>foo<br>bar</p>`. Prefix and suffix go through the same
    // substitution so the three fields are consistent.
    const rawText = root.textContent ?? '';
    const textRange = TextRange.fromRange(range).relativeTo(root);
    const rawStart = textRange.start.offset;
    const rawEnd = textRange.end.offset;

    // Number of characters around the quote to capture as context. We currently
    // always use a fixed amount, but it would be better if this code was aware
    // of logical boundaries in the document (paragraph, article etc.) to avoid
    // capturing text unrelated to the quote.
    //
    // In regular prose the ideal content would often be the surrounding sentence.
    // This is a natural unit of meaning which enables displaying quotes in
    // context even when the document is not available. We could use `Intl.Segmenter`
    // for this when available.
    const contextLen = 32;

    const exact = renderedTextFromRange(range);
    const prefixRange = TextRange.fromOffsets(
      root,
      Math.max(0, rawStart - contextLen),
      rawStart,
    ).toRange();
    const prefix = renderedTextFromRange(prefixRange);
    const suffixRange = TextRange.fromOffsets(
      root,
      rawEnd,
      Math.min(rawText.length, rawEnd + contextLen),
    ).toRange();
    const suffix = renderedTextFromRange(suffixRange);

    return new TextQuoteAnchor(root, exact, { prefix, suffix });
  }

  static fromSelector(
    root: Element,
    selector: TextQuoteSelector,
  ): TextQuoteAnchor {
    const { prefix, suffix } = selector;
    return new TextQuoteAnchor(root, selector.exact, { prefix, suffix });
  }

  toSelector(): TextQuoteSelector {
    return {
      type: 'TextQuoteSelector',
      exact: this.exact,
      prefix: this.context.prefix,
      suffix: this.context.suffix,
    };
  }

  toRange(options: QuoteMatchOptions = {}): Range {
    return this.toPositionAnchor(options).toRange();
  }

  /**
   * Like `toPositionAnchor`, but also returns how good the match is, from 0
   * to 1. (Added; not in Hypothesis.)
   */
  toMatch(
    options: QuoteMatchOptions = {},
  ): { anchor: TextPositionAnchor; score: number } {
    const { text, brPositionsInText } = renderedTextOf(this.root);
    const match = matchQuote(text, this.exact, {
      ...this.context,
      hint: options.hint,
    });
    if (!match) {
      throw new Error('Quote not found');
    }
    return {
      anchor: new TextPositionAnchor(
        this.root,
        renderedOffsetToRaw(brPositionsInText, match.start),
        renderedOffsetToRaw(brPositionsInText, match.end),
      ),
      score: match.score,
    };
  }

  toPositionAnchor(options: QuoteMatchOptions = {}): TextPositionAnchor {
    // Match against rendered text (with `<br>` substituted by a space), the
    // same representation used when the selector was created. Then
    // translate the match offsets back to raw `textContent` positions for
    // `TextPositionAnchor`.
    const { text, brPositionsInText } = renderedTextOf(this.root);
    const match = matchQuote(text, this.exact, {
      ...this.context,
      hint: options.hint,
    });
    if (!match) {
      throw new Error('Quote not found');
    }
    return new TextPositionAnchor(
      this.root,
      renderedOffsetToRaw(brPositionsInText, match.start),
      renderedOffsetToRaw(brPositionsInText, match.end),
    );
  }
}
