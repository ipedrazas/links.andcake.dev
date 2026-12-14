package reviews

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTargetJSON(t *testing.T) {
	target := Target{
		Quote:    TextQuote{Exact: "the passage", Prefix: "before ", Suffix: " after"},
		Position: TextPosition{Start: 120, End: 131},
	}
	data, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	// The W3C Web Annotation form, so the data means something elsewhere.
	const want = `{"selector":[` +
		`{"type":"TextQuoteSelector","exact":"the passage","prefix":"before ","suffix":" after"},` +
		`{"type":"TextPositionSelector","start":120,"end":131}]}`
	if string(data) != want {
		t.Errorf("encoded as\n%s\nwant\n%s", data, want)
	}

	var decoded Target
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != target {
		t.Errorf("decoded %+v, want %+v", decoded, target)
	}

	t.Run("selectors in either order, without context", func(t *testing.T) {
		var decoded Target
		err := json.Unmarshal([]byte(`{"selector":[
			{"type":"TextPositionSelector","start":0,"end":4},
			{"type":"TextQuoteSelector","exact":"text"}]}`), &decoded)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.Quote.Exact != "text" || decoded.Position != (TextPosition{Start: 0, End: 4}) {
			t.Errorf("decoded %+v", decoded)
		}
	})
}

func TestTargetRejectsWhatItCannotUse(t *testing.T) {
	quote := func(exact string) string { return `{"type":"TextQuoteSelector","exact":"` + exact + `"}` }
	position := func(start, end string) string {
		return `{"type":"TextPositionSelector","start":` + start + `,"end":` + end + `}`
	}
	long := strings.Repeat("x", MaxQuoteLength+1)

	for name, selectors := range map[string]string{
		"no selectors":       ``,
		"quote only":         quote("text"),
		"position only":      position("1", "5"),
		"two quotes":         quote("a") + "," + quote("b") + "," + position("1", "5"),
		"two positions":      quote("a") + "," + position("1", "5") + "," + position("1", "5"),
		"unknown selector":   quote("a") + "," + position("1", "5") + `,{"type":"CssSelector","value":"p"}`,
		"blank quote":        quote("  ") + "," + position("1", "5"),
		"quote too long":     quote(long) + "," + position("1", "5"),
		"context too long":   `{"type":"TextQuoteSelector","exact":"a","prefix":"` + long + `"},` + position("1", "5"),
		"negative start":     quote("a") + "," + position("-1", "5"),
		"end before start":   quote("a") + "," + position("9", "5"),
		"empty range":        quote("a") + "," + position("5", "5"),
		"absurd offset":      quote("a") + "," + position("1", "99999999999"),
		"position not whole": quote("a") + "," + position("1.5", "5"),
		"quote without text": `{"type":"TextQuoteSelector"},` + position("1", "5"),
		"position half set":  quote("a") + `,{"type":"TextPositionSelector","start":1}`,
	} {
		var target Target
		if err := json.Unmarshal([]byte(`{"selector":[`+selectors+`]}`), &target); err == nil {
			t.Errorf("%s: accepted as %+v", name, target)
		}
	}
}

func TestAuthorName(t *testing.T) {
	chosen, blank := "Ada L.", "  "
	for _, tt := range []struct {
		display *string
		email   string
		want    string
	}{
		{&chosen, "ada@example.com", "Ada L."},
		{nil, "ada@example.com", "ada"},
		{&blank, "ada.lovelace@example.com", "ada.lovelace"},
	} {
		if got := authorName(tt.display, tt.email); got != tt.want {
			t.Errorf("authorName(%v, %q) = %q, want %q", tt.display, tt.email, got, tt.want)
		}
	}
}
