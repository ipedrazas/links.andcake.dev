package capture

import (
	"regexp"
	"strings"
)

// cssURL matches url(...) with or without quotes, and @import "..." in its
// string form. This is a pattern match, not a CSS parser: good enough for the
// spike, with the known gaps listed in the spike report.
var cssURL = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^)'"\s]*))\s*\)|@import\s+(?:"([^"]*)"|'([^']*)')`)

// blankURL replaces a reference that could not be captured. It is a valid,
// empty resource, so the browser makes no request for it.
const blankURL = "data:,"

// fontDisplay matches the two font-display values that let a browser give up
// on a web font that is not ready at once. A snapshot should render the same
// way every time, so they become "swap".
var fontDisplay = regexp.MustCompile(`(?i)(font-display\s*:\s*)(optional|fallback)`)

// rewriteCSS replaces every URL in css with the result of resolve. Data URLs
// and fragment-only references are left alone.
func rewriteCSS(css string, resolve func(ref string) string) string {
	css = fontDisplay.ReplaceAllString(css, "${1}swap")
	return cssURL.ReplaceAllStringFunc(css, func(match string) string {
		groups := cssURL.FindStringSubmatch(match)
		isImport := groups[4] != "" || groups[5] != "" || strings.HasPrefix(strings.ToLower(match), "@import")

		ref := groups[1] + groups[2] + groups[3] + groups[4] + groups[5]
		ref = strings.TrimSpace(ref)
		if ref == "" || keepAsIs(ref) {
			return match
		}

		replaced := `"` + resolve(ref) + `"`
		if isImport {
			return "@import " + replaced
		}
		return "url(" + replaced + ")"
	})
}

// keepAsIs reports whether a reference needs no capture.
func keepAsIs(ref string) bool {
	lower := strings.ToLower(ref)
	return strings.HasPrefix(lower, "data:") || strings.HasPrefix(ref, "#") || strings.HasPrefix(lower, "about:")
}
