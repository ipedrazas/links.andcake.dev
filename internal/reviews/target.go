package reviews

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Limits on what a thread may hold.
const (
	MaxQuoteLength   = 10_000 // characters of selected text
	maxContextLength = 200    // characters of text kept either side of it
	maxTextOffset    = 100_000_000
	MaxCommentLength = 10_000 // characters in one comment
)

// Selector types, as named by the W3C Web Annotation Data Model.
const (
	textQuoteSelector    = "TextQuoteSelector"
	textPositionSelector = "TextPositionSelector"
)

// Target says which passage of a snapshot a thread is about. It is a W3C Web
// Annotation target with two selectors for the same passage: the text itself
// with a little of what surrounds it, and its offsets in the document's text.
// The offsets are quick and exact; the quote finds the passage again if the
// offsets no longer fit.
type Target struct {
	Quote    TextQuote
	Position TextPosition
}

// TextQuote is the selected text and the text just before and after it.
type TextQuote struct {
	Exact  string
	Prefix string
	Suffix string
}

// TextPosition is the passage's start and end, counted in UTF-16 code units
// from the start of the page's text, as browsers count.
type TextPosition struct {
	Start int
	End   int
}

// selectorJSON is one entry of a target's selector list. Which fields are
// used depends on Type.
type selectorJSON struct {
	Type   string  `json:"type"`
	Exact  *string `json:"exact,omitempty"`
	Prefix string  `json:"prefix,omitempty"`
	Suffix string  `json:"suffix,omitempty"`
	Start  *int    `json:"start,omitempty"`
	End    *int    `json:"end,omitempty"`
}

type targetJSON struct {
	Selector []selectorJSON `json:"selector"`
}

// MarshalJSON writes the target in its W3C form.
func (t Target) MarshalJSON() ([]byte, error) {
	return json.Marshal(targetJSON{Selector: []selectorJSON{
		{Type: textQuoteSelector, Exact: &t.Quote.Exact, Prefix: t.Quote.Prefix, Suffix: t.Quote.Suffix},
		{Type: textPositionSelector, Start: &t.Position.Start, End: &t.Position.End},
	}})
}

// UnmarshalJSON reads a target and checks it, so a Target that was decoded
// without error is always complete and within limits.
func (t *Target) UnmarshalJSON(data []byte) error {
	var raw targetJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("target: %w", err)
	}
	var quote, position *selectorJSON
	for i := range raw.Selector {
		selector := &raw.Selector[i]
		switch selector.Type {
		case textQuoteSelector:
			if quote != nil {
				return fmt.Errorf("target has more than one %s", textQuoteSelector)
			}
			quote = selector
		case textPositionSelector:
			if position != nil {
				return fmt.Errorf("target has more than one %s", textPositionSelector)
			}
			position = selector
		default:
			return fmt.Errorf("target has a selector of unknown type %q", selector.Type)
		}
	}
	if quote == nil || quote.Exact == nil {
		return fmt.Errorf("target needs a %s with the selected text", textQuoteSelector)
	}
	if position == nil || position.Start == nil || position.End == nil {
		return fmt.Errorf("target needs a %s with a start and an end", textPositionSelector)
	}

	parsed := Target{
		Quote:    TextQuote{Exact: *quote.Exact, Prefix: quote.Prefix, Suffix: quote.Suffix},
		Position: TextPosition{Start: *position.Start, End: *position.End},
	}
	if err := parsed.validate(); err != nil {
		return err
	}
	*t = parsed
	return nil
}

func (t Target) validate() error {
	switch {
	case strings.TrimSpace(t.Quote.Exact) == "":
		return fmt.Errorf("the selection has no text in it")
	case utf8.RuneCountInString(t.Quote.Exact) > MaxQuoteLength:
		return fmt.Errorf("the selection is too long; the limit is %d characters", MaxQuoteLength)
	case utf8.RuneCountInString(t.Quote.Prefix) > maxContextLength, utf8.RuneCountInString(t.Quote.Suffix) > maxContextLength:
		return fmt.Errorf("the text around the selection is too long")
	case t.Position.Start < 0 || t.Position.End <= t.Position.Start || t.Position.End > maxTextOffset:
		return fmt.Errorf("the selection's position is not valid")
	}
	return nil
}
