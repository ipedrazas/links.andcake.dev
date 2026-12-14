package capture

import (
	"context"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// assetDir is where a snapshot's document finds its assets.
const assetDir = "a/"

// removedElements can run code, load other documents or change how URLs
// resolve. None of them belongs in a frozen copy.
var removedElements = map[atom.Atom]bool{
	atom.Script:   true,
	atom.Noscript: true, // would render if scripts are off, duplicating content
	atom.Base:     true,
	atom.Iframe:   true,
	atom.Frame:    true,
	atom.Object:   true,
	atom.Embed:    true,
	atom.Applet:   true,
}

// droppedAttributes are meaningless or harmful once the page is frozen.
var droppedAttributes = map[string]bool{
	"srcset": true, "sizes": true, "integrity": true, "crossorigin": true,
	"nonce": true, "ping": true, "formaction": true, "action": true,
	"srcdoc": true, "background": true, "manifest": true,
}

// rewriter cleans a parsed document and points its sub-resources at captured
// assets.
type rewriter struct {
	ctx     context.Context
	base    *url.URL
	fetcher *fetcher
}

// process cleans doc in place.
func (r *rewriter) process(doc *html.Node) {
	r.strip(doc)
	r.prefetch(doc)
	r.rewrite(doc)
	ensureCharset(doc)
}

// strip removes unwanted elements and attributes.
func (r *rewriter) strip(n *html.Node) {
	for child := n.FirstChild; child != nil; {
		next := child.NextSibling
		if child.Type == html.ElementNode && r.shouldRemove(child) {
			n.RemoveChild(child)
		} else {
			r.strip(child)
		}
		child = next
	}

	if n.Type != html.ElementNode {
		return
	}
	kept := n.Attr[:0]
	for _, attr := range n.Attr {
		name := strings.ToLower(attr.Key)
		switch {
		case strings.HasPrefix(name, "on"), droppedAttributes[name]:
			continue
		case isURLAttribute(name) && isScriptURL(attr.Val):
			continue
		}
		kept = append(kept, attr)
	}
	n.Attr = kept
}

func (r *rewriter) shouldRemove(n *html.Node) bool {
	if removedElements[n.DataAtom] {
		return true
	}
	switch n.DataAtom {
	case atom.Meta:
		// Refresh, CSP and other http-equiv directives; charset is re-added.
		return attrValue(n, "http-equiv") != "" || attrValue(n, "charset") != ""
	case atom.Link:
		return !isStylesheet(n) && !isIcon(n)
	case atom.Source, atom.Track:
		// Audio and video sources; pictures were pinned in the page.
		return true
	}
	return false
}

// prefetch downloads every asset the document refers to, in parallel, so the
// sequential rewrite that follows finds them already captured.
func (r *rewriter) prefetch(doc *html.Node) {
	var wg sync.WaitGroup
	seen := map[string]bool{}
	walk(doc, func(n *html.Node) {
		for _, attr := range assetAttributes(n) {
			abs, ok := r.absolute(attrValue(n, attr))
			if !ok || seen[abs] {
				continue
			}
			seen[abs] = true
			target, _ := splitFragment(abs)
			wg.Go(func() { r.fetcher.get(r.ctx, target, r.base.String(), nil) })
		}
	})
	wg.Wait()
}

// rewrite points asset references at captured copies and makes links
// absolute, so they lead to the original site.
func (r *rewriter) rewrite(doc *html.Node) {
	var missingSheets []*html.Node

	walk(doc, func(n *html.Node) {
		for _, attr := range assetAttributes(n) {
			value := attrValue(n, attr)
			if value == "" || keepAsIs(value) {
				continue
			}
			name, fragment := "", ""
			if abs, ok := r.absolute(value); ok {
				var target string
				target, fragment = splitFragment(abs)
				name = r.fetcher.get(r.ctx, target, r.base.String(), nil)
			}
			switch {
			case name != "":
				setAttr(n, attr, assetDir+name+fragment)
			case isStylesheet(n):
				missingSheets = append(missingSheets, n)
			default:
				removeAttr(n, attr)
				setAttr(n, "data-capture-missing", value)
			}
		}

		if n.DataAtom == atom.Video || n.DataAtom == atom.Audio {
			removeAttr(n, "src")
			removeAttr(n, "autoplay")
		}
		if n.DataAtom == atom.A || n.DataAtom == atom.Area {
			if abs, ok := r.absolute(attrValue(n, "href")); ok {
				setAttr(n, "href", abs)
			}
		}
		if style := attrValue(n, "style"); strings.Contains(style, "url(") {
			setAttr(n, "style", r.css(style))
		}
		if n.DataAtom == atom.Style && n.FirstChild != nil {
			n.FirstChild.Data = r.css(n.FirstChild.Data)
		}
	})

	for _, n := range missingSheets {
		n.Parent.RemoveChild(n)
	}
}

// css rewrites the URLs in CSS that lives in the document itself.
func (r *rewriter) css(css string) string {
	return rewriteCSS(css, func(ref string) string {
		abs, ok := r.absolute(ref)
		if !ok {
			return blankURL
		}
		if name := r.fetcher.get(r.ctx, abs, r.base.String(), nil); name != "" {
			return assetDir + name
		}
		return blankURL
	})
}

// absolute resolves ref against the document's base URL. It reports false for
// anything that is not an http(s) URL.
func (r *rewriter) absolute(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "#") {
		return "", false
	}
	abs, err := r.base.Parse(ref)
	if err != nil || (abs.Scheme != "http" && abs.Scheme != "https") {
		return "", false
	}
	return abs.String(), true
}

// assetAttributes lists the attributes of n that name a sub-resource to
// capture.
func assetAttributes(n *html.Node) []string {
	if n.Type != html.ElementNode {
		return nil
	}
	switch n.DataAtom {
	case atom.Img:
		return []string{"src"}
	case atom.Input:
		if strings.EqualFold(attrValue(n, "type"), "image") {
			return []string{"src"}
		}
	case atom.Video:
		return []string{"poster"}
	case atom.Link:
		return []string{"href"} // only stylesheets and icons survive strip
	case atom.Image: // SVG <image>
		return []string{"href", "xlink:href"}
	}
	// SVG <use> can point into a sprite file: sprite.svg#icon. A reference
	// to the same document (#icon) is skipped by the caller.
	if n.Data == "use" {
		return []string{"href", "xlink:href"}
	}
	return nil
}

// splitFragment separates a URL from its #fragment, which names a part of
// the resource and is not sent to the server.
func splitFragment(abs string) (target, fragment string) {
	if i := strings.IndexByte(abs, '#'); i >= 0 {
		return abs[:i], abs[i:]
	}
	return abs, ""
}

func isStylesheet(n *html.Node) bool { return n.DataAtom == atom.Link && hasRel(n, "stylesheet") }

func isIcon(n *html.Node) bool {
	return n.DataAtom == atom.Link && (hasRel(n, "icon") || hasRel(n, "apple-touch-icon"))
}

func hasRel(n *html.Node, want string) bool {
	for rel := range strings.FieldsSeq(strings.ToLower(attrValue(n, "rel"))) {
		if rel == want {
			return true
		}
	}
	return false
}

func isURLAttribute(name string) bool {
	switch name {
	case "href", "src", "xlink:href", "poster", "data", "cite":
		return true
	}
	return false
}

// isScriptURL reports whether a URL would run code. Browsers ignore
// whitespace and control characters inside the scheme, so remove them first.
func isScriptURL(value string) bool {
	cleaned := strings.Map(func(r rune) rune {
		if r <= ' ' {
			return -1
		}
		return r
	}, value)
	lower := strings.ToLower(cleaned)
	return strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "vbscript:")
}

// ensureCharset declares UTF-8, which is what snapshots are written in.
func ensureCharset(doc *html.Node) {
	var head *html.Node
	walk(doc, func(n *html.Node) {
		if head == nil && n.DataAtom == atom.Head {
			head = n
		}
	})
	if head == nil {
		return
	}
	meta := &html.Node{
		Type:     html.ElementNode,
		Data:     "meta",
		DataAtom: atom.Meta,
		Attr:     []html.Attribute{{Key: "charset", Val: "utf-8"}},
	}
	head.InsertBefore(meta, head.FirstChild)
}

func walk(n *html.Node, visit func(*html.Node)) {
	visit(n)
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		walk(child, visit)
	}
}

// attrKey returns the attribute's name as written in markup. The parser
// stores a namespaced attribute such as xlink:href as namespace plus key.
func attrKey(a html.Attribute) string {
	if a.Namespace != "" {
		return a.Namespace + ":" + a.Key
	}
	return a.Key
}

func attrValue(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(attrKey(a), key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, value string) {
	for i, a := range n.Attr {
		if strings.EqualFold(attrKey(a), key) {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: value})
}

func removeAttr(n *html.Node, key string) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		if !strings.EqualFold(attrKey(a), key) {
			kept = append(kept, a)
		}
	}
	n.Attr = kept
}
