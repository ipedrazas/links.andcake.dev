//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

const commentFixtureURL = fixtureURL + "comment.html"

var snapshotAttr = regexp.MustCompile(`data-snapshot-id="([0-9a-f-]{36})"`)

// liveReview creates a review of a page, waits for its capture and accepts
// it. It returns the review's id and its snapshot's id.
func liveReview(t *testing.T, pageURL string) (reviewID, snapshotID string) {
	t.Helper()
	reviewID = createReview(t, pageURL)
	if status := waitForCapture(t, reviewID); status != "ready" {
		t.Fatalf("capture of %s ended %q", pageURL, status)
	}
	reviewURL := env(t, "BASE_URL") + "/reviews/" + reviewID
	match := snapshotAttr.FindStringSubmatch(get(t, reviewURL).Body)
	if match == nil {
		t.Fatal("the review page does not name its snapshot")
	}
	if resp := do(t, http.MethodPost, reviewURL+"/accept", url.Values{"snapshot": {match[1]}}); resp.Code != http.StatusSeeOther {
		t.Fatalf("accept: status %d", resp.Code)
	}
	return reviewID, match[1]
}

// postJSON sends a JSON request to the app and returns the response.
func postJSON(t *testing.T, path, contentType string, body any) response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env(t, "BASE_URL")+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // test helper
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{Code: resp.StatusCode, Header: resp.Header, Body: string(text)}
}

type object = map[string]any

func target(exact string, start, end int) object {
	return object{"selector": []object{
		{"type": "TextQuoteSelector", "exact": exact, "prefix": "before ", "suffix": " after"},
		{"type": "TextPositionSelector", "start": start, "end": end},
	}}
}

func TestThreadsAPI(t *testing.T) {
	reviewID, snapshotID := liveReview(t, commentFixtureURL)
	path := "/api/reviews/" + reviewID + "/threads"
	valid := object{"snapshot_id": snapshotID, "target": target("Plain first line.", 1, 18), "body": "  A comment.  "}

	t.Run("a new thread is stored and listed", func(t *testing.T) {
		created := postJSON(t, path, "application/json", valid)
		if created.Code != http.StatusCreated {
			t.Fatalf("create: status %d %s", created.Code, created.Body)
		}
		listed := get(t, env(t, "BASE_URL")+path)
		var body struct {
			SnapshotID string `json:"snapshot_id"`
			Threads    []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Target struct {
					Selector []object `json:"selector"`
				} `json:"target"`
				Comments []struct {
					Body   string            `json:"body"`
					Author map[string]string `json:"author"`
				} `json:"comments"`
			} `json:"threads"`
		}
		if err := json.Unmarshal([]byte(listed.Body), &body); err != nil {
			t.Fatalf("list: %v in %s", err, listed.Body)
		}
		if body.SnapshotID != snapshotID || len(body.Threads) != 1 {
			t.Fatalf("list = %s", listed.Body)
		}
		thread := body.Threads[0]
		if thread.Status != "open" || len(thread.Comments) != 1 || thread.Comments[0].Body != "A comment." {
			t.Errorf("thread = %+v", thread)
		}
		if thread.Comments[0].Author["name"] == "" || strings.Contains(listed.Body, "@") {
			t.Errorf("author should have a name and no email address: %s", listed.Body)
		}
		// Both selectors come back, in the W3C form.
		if len(thread.Target.Selector) != 2 ||
			thread.Target.Selector[0]["type"] != "TextQuoteSelector" || thread.Target.Selector[0]["exact"] != "Plain first line." ||
			thread.Target.Selector[1]["type"] != "TextPositionSelector" || thread.Target.Selector[1]["end"] != float64(18) {
			t.Errorf("target = %+v", thread.Target)
		}
	})

	t.Run("requests that are not acceptable", func(t *testing.T) {
		with := func(key string, value any) object {
			copied := object{}
			for k, v := range valid {
				copied[k] = v
			}
			copied[key] = value
			return copied
		}
		for name, tt := range map[string]struct {
			body any
			want int
		}{
			"empty comment":        {with("body", "   "), http.StatusUnprocessableEntity},
			"comment too long":     {with("body", strings.Repeat("x", 10_001)), http.StatusUnprocessableEntity},
			"another snapshot":     {with("snapshot_id", "01900000-0000-7000-8000-000000000000"), http.StatusConflict},
			"no quote":             {with("target", object{"selector": []object{{"type": "TextPositionSelector", "start": 1, "end": 2}}}), http.StatusBadRequest},
			"empty quote":          {with("target", target("  ", 1, 2)), http.StatusBadRequest},
			"backwards position":   {with("target", target("text", 9, 2)), http.StatusBadRequest},
			"unknown selector":     {with("target", object{"selector": []object{{"type": "XPathSelector"}}}), http.StatusBadRequest},
			"unknown field":        {with("author_id", "someone-else"), http.StatusBadRequest},
			"not an object at all": {"hello", http.StatusBadRequest},
		} {
			if resp := postJSON(t, path, "application/json", tt.body); resp.Code != tt.want || !strings.Contains(resp.Body, `"error"`) {
				t.Errorf("%s: status %d %s, want %d with an error message", name, resp.Code, resp.Body, tt.want)
			}
		}
		// A form post is what a forged cross-site request could send.
		if resp := postJSON(t, path, "text/plain", valid); resp.Code != http.StatusUnsupportedMediaType {
			t.Errorf("text/plain: status %d, want 415", resp.Code)
		}
		if resp := postJSON(t, "/api/reviews/01900000-0000-7000-8000-000000000000/threads", "application/json", valid); resp.Code != http.StatusNotFound {
			t.Errorf("unknown review: status %d, want 404", resp.Code)
		}
	})

	t.Run("a review that is still a preview takes no comments", func(t *testing.T) {
		previewID := createReview(t, commentFixtureURL)
		if status := waitForCapture(t, previewID); status != "ready" {
			t.Fatalf("capture ended %q", status)
		}
		page := get(t, env(t, "BASE_URL")+"/reviews/"+previewID)
		preview := snapshotAttr.FindStringSubmatch(page.Body)
		if preview == nil || strings.Contains(page.Body, `id="panel"`) {
			t.Fatalf("a preview should name its snapshot and have no comment panel")
		}
		body := object{"snapshot_id": preview[1], "target": target("Plain first line.", 1, 18), "body": "Too early."}
		previewPath := "/api/reviews/" + previewID + "/threads"
		if resp := postJSON(t, previewPath, "application/json", body); resp.Code != http.StatusConflict {
			t.Errorf("comment on a preview: status %d %s, want 409", resp.Code, resp.Body)
		}
		if listed := get(t, env(t, "BASE_URL")+previewPath); !strings.Contains(listed.Body, `"threads":[]`) {
			t.Errorf("preview has threads: %s", listed.Body)
		}
	})
}

// ---- In a browser -------------------------------------------------------

func eval[T any](t *testing.T, tab *browserTab, expression string) T {
	t.Helper()
	value, err := chromedp.Run(tab.ctx, chromedp.Evaluate[T](expression))
	if err != nil {
		t.Fatalf("evaluate %s: %v", expression, err)
	}
	return value
}

const (
	mousePressed  = input.DispatchMouseEventTypeMousePressed
	mouseMoved    = input.DispatchMouseEventTypeMouseMoved
	mouseReleased = input.DispatchMouseEventTypeMouseReleased
)

// mouse sends a real mouse event at a point in the window.
func (tab *browserTab) mouse(t *testing.T, kind input.DispatchMouseEventType, x, y float64) {
	t.Helper()
	// A move is sent with the button held, as in a drag.
	params := input.DispatchMouseEventParams{
		Type: kind, X: x, Y: y, Button: input.MouseButtonLeft, Buttons: 1, ClickCount: 1,
	}
	if kind == mouseReleased {
		params.Buttons = 0
	}
	if _, err := chromedp.Call(tab.ctx, input.DispatchMouseEvent, params); err != nil {
		t.Fatalf("mouse %s at %v,%v: %v", kind, x, y, err)
	}
}

// line is where a line of the comment fixture is, in the snapshot frame.
func (tab *browserTab) line(t *testing.T, number int, x float64) (float64, float64) {
	t.Helper()
	corner := eval[[]float64](t, tab, `(() => {
		const r = document.querySelector("iframe#snapshot").getBoundingClientRect();
		return [r.left, r.top];
	})()`)
	return corner[0] + x, corner[1] + float64(number)*40 + 20
}

// selectLines drags the mouse from the start of one line of the fixture to
// the end of another, as a person selecting text would.
func (tab *browserTab) selectLines(t *testing.T, from, to int) {
	t.Helper()
	startX, startY := tab.line(t, from, 1)
	endX, endY := tab.line(t, to, 880)
	tab.mouse(t, mousePressed, startX, startY)
	tab.mouse(t, mouseMoved, (startX+endX)/2, (startY+endY)/2)
	tab.mouse(t, mouseMoved, endX, endY)
	tab.mouse(t, mouseReleased, endX, endY)
}

// comment writes a comment on the current selection and waits for its
// thread to appear, anchored.
func (tab *browserTab) comment(t *testing.T, text string) {
	t.Helper()
	tab.waitFor(t, "the Comment button on the selection", `document.getElementById("comment-button").hidden === false`)
	before := eval[int](t, tab, `document.querySelectorAll(".thread[data-thread-id]").length`)
	eval[bool](t, tab, `(() => { document.getElementById("comment-button").click(); return true; })()`)
	tab.waitFor(t, "the comment form", `document.getElementById("comment-text") !== null`)
	eval[bool](t, tab, fmt.Sprintf(`(() => {
		const text = document.getElementById("comment-text");
		text.value = %q;
		text.form.requestSubmit();
		return true;
	})()`, text))
	tab.waitFor(t, "the new thread, level with its passage", fmt.Sprintf(
		`document.querySelectorAll('.thread[data-thread-id][data-anchored="true"]').length === %d &&
		 document.getElementById("comment-text") === null`, before+1))
}

type card struct {
	Quote     string  `json:"quote"`
	Body      string  `json:"body"`
	Anchored  string  `json:"anchored"`
	AnchorTop float64 `json:"anchorTop"` // -1 if the passage was not found
	Focused   bool    `json:"focused"`
	Top       float64 `json:"top"`
	Bottom    float64 `json:"bottom"`
	FrameTop  float64 `json:"frameTop"`
}

// cards reads the thread cards in the panel, in document order.
func (tab *browserTab) cards(t *testing.T) []card {
	t.Helper()
	// Cards glide to their places; measure them once they have arrived.
	tab.waitFor(t, "the cards to settle", `document.getAnimations().length === 0`)
	return eval[[]card](t, tab, `(() => {
		const frameTop = document.querySelector("iframe#snapshot").getBoundingClientRect().top;
		return [...document.querySelectorAll(".thread[data-thread-id]")].map((el) => {
			const r = el.getBoundingClientRect();
			return {
				quote: el.querySelector(".quote").textContent,
				body: el.querySelector(".body").textContent,
				anchored: el.dataset.anchored,
				anchorTop: el.dataset.anchorTop === "" ? -1 : Number(el.dataset.anchorTop),
				focused: el.classList.contains("focused"),
				top: r.top, bottom: r.bottom, frameTop,
			};
		});
	})()`)
}

func checkNoOverlap(t *testing.T, cards []card) {
	t.Helper()
	for i := 1; i < len(cards); i++ {
		if cards[i].Top < cards[i-1].Bottom {
			t.Errorf("card %d (top %.0f) overlaps card %d (bottom %.0f)", i, cards[i].Top, i-1, cards[i-1].Bottom)
		}
	}
}

func TestCommentOnASelection(t *testing.T) {
	reviewID, snapshotID := liveReview(t, commentFixtureURL)
	tab := openBrowserTab(t)
	tab.viewport(t, 1280, 800)
	tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
	ready := `document.getElementById("panel")?.dataset.loaded === "true" &&
		document.querySelector("iframe#snapshot")?.dataset.sized === "true"`
	tab.waitFor(t, "the review and its comments to load", ready)

	if hint := eval[bool](t, tab, `document.getElementById("panel-empty").hidden`); hint {
		t.Error("with no comments, the panel should say how to make one")
	}

	// A selection across two paragraphs, a link, emphasis and bold text.
	tab.selectLines(t, 0, 1)
	tab.comment(t, "Across two paragraphs.")
	// A selection inside one paragraph, overlapping the first.
	tab.selectLines(t, 1, 1)
	tab.comment(t, "Just the second line.\n<b>Not bold</b>")

	const (
		wide   = "Plain first line.\nLinked words then emphasis and bold here."
		within = "Linked words then emphasis and bold here."
	)
	check := func(t *testing.T, cards []card) {
		t.Helper()
		if len(cards) != 2 {
			t.Fatalf("%d cards, want 2: %+v", len(cards), cards)
		}
		if cards[0].Quote != wide || cards[1].Quote != within {
			t.Errorf("quotes = %q and %q", cards[0].Quote, cards[1].Quote)
		}
		if cards[0].Body != "Across two paragraphs." || cards[1].Body != "Just the second line.\n<b>Not bold</b>" {
			t.Errorf("bodies = %q and %q", cards[0].Body, cards[1].Body)
		}
		// The passages start on lines 0 and 1 of the fixture, 40px apart.
		first, second := cards[0].AnchorTop, cards[1].AnchorTop
		if first < 0 || first >= 40 || second != first+40 {
			t.Errorf("passages found at %v and %v, want the first line and the one 40px below", first, second)
		}
		checkNoOverlap(t, cards)
	}

	before := tab.cards(t)
	check(t, before)
	if !before[1].Focused || before[0].Focused {
		t.Errorf("the thread just written should be the focused one: %+v", before)
	}
	if markup := eval[int](t, tab, `document.querySelectorAll(".thread b").length`); markup != 0 {
		t.Error("a comment's text was rendered as HTML")
	}

	t.Run("after a reload the highlights are where they were", func(t *testing.T) {
		tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
		tab.waitFor(t, "both threads to be found again",
			`document.querySelectorAll('.thread[data-anchored="true"]').length === 2`)
		after := tab.cards(t)
		check(t, after)
		// With nothing focused, the first card is level with its passage and
		// the second, which wants to be 40px lower, sits just beneath it.
		if after[0].Top-after[0].FrameTop != after[0].AnchorTop || after[0].Focused || after[1].Focused {
			t.Errorf("cards after reload: %+v", after)
		}
		if after[0].AnchorTop != before[0].AnchorTop || after[1].AnchorTop != before[1].AnchorTop {
			t.Errorf("passages moved: %v, %v before and %v, %v after",
				before[0].AnchorTop, before[1].AnchorTop, after[0].AnchorTop, after[1].AnchorTop)
		}
	})

	t.Run("clicking a highlight focuses its thread, and the other way round", func(t *testing.T) {
		// Line 0 is covered only by the first thread.
		x, y := tab.line(t, 0, 30)
		tab.mouse(t, mousePressed, x, y)
		tab.mouse(t, mouseReleased, x, y)
		tab.waitFor(t, "the first thread to be focused", `document.querySelector(".thread.focused .body")?.textContent === "Across two paragraphs."`)
		if cards := tab.cards(t); cards[0].Top-cards[0].FrameTop != cards[0].AnchorTop {
			t.Errorf("the focused card is not level with its passage: %+v", cards[0])
		}

		// Line 1 is covered by both; the newer thread is on top.
		x, y = tab.line(t, 1, 30)
		tab.mouse(t, mousePressed, x, y)
		tab.mouse(t, mouseReleased, x, y)
		tab.waitFor(t, "the second thread to be focused", `document.querySelector(".thread.focused .body")?.textContent.startsWith("Just the second line.")`)
		checkNoOverlap(t, tab.cards(t))

		// A click on plain text lets go of the thread, and does not follow
		// the link that the commented text is in.
		x, y = tab.line(t, 2, 30)
		tab.mouse(t, mousePressed, x, y)
		tab.mouse(t, mouseReleased, x, y)
		tab.waitFor(t, "no thread to be focused", `document.querySelector(".thread.focused") === null`)
	})

	t.Run("clicking a thread scrolls to its passage", func(t *testing.T) {
		tab.selectLines(t, 2, 2)
		tab.comment(t, "Third.")
		eval[bool](t, tab, `(() => { window.scrollTo(0, 800); return true; })()`)
		tab.waitFor(t, "the page to scroll away", `window.scrollY > 500`)
		eval[bool](t, tab, `(() => { document.querySelectorAll(".thread[data-thread-id]")[2].click(); return true; })()`)
		tab.waitFor(t, "the page to scroll back to the passage", `window.scrollY < 100`)
	})

	t.Run("a passage that cannot be found is listed, not lost", func(t *testing.T) {
		lost := object{
			"snapshot_id": snapshotID,
			"target":      target("Quoted words that appear nowhere in this fixture, not even nearly.", 5000, 5065),
			"body":        "About something that is gone.",
		}
		if resp := postJSON(t, "/api/reviews/"+reviewID+"/threads", "application/json", lost); resp.Code != http.StatusCreated {
			t.Fatalf("create: status %d %s", resp.Code, resp.Body)
		}
		// A passage that is on the page, but not where the thread says and
		// not with the text around it that the thread says, is still found
		// by its words.
		moved := object{
			"snapshot_id": snapshotID,
			"target":      target("Far away line.", 3, 17),
			"body":        "Found by its words.",
		}
		if resp := postJSON(t, "/api/reviews/"+reviewID+"/threads", "application/json", moved); resp.Code != http.StatusCreated {
			t.Fatalf("create: status %d %s", resp.Code, resp.Body)
		}

		tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
		tab.waitFor(t, "five threads, one of them not found", `
			document.querySelectorAll('.thread[data-anchored="true"]').length === 4 &&
			document.querySelectorAll('.thread[data-anchored="false"]').length === 1`)
		shown := eval[bool](t, tab, `(() => {
			const card = document.querySelector('.thread[data-anchored="false"]');
			return card.querySelector(".body").textContent === "About something that is gone." &&
				getComputedStyle(card.querySelector(".lost")).display !== "none";
		})()`)
		if !shown {
			t.Error("the thread without a passage should be shown with a note")
		}
		cards := tab.cards(t)
		checkNoOverlap(t, cards)
		// The passage found by its words is far down the page, on the line
		// 1620px from the top, and its card is level with it.
		far := cards[len(cards)-1]
		if far.Body != "Found by its words." || far.AnchorTop < 1620 || far.AnchorTop >= 1660 || far.Top-far.FrameTop != far.AnchorTop {
			t.Errorf("the thread on the far line: %+v", far)
		}
	})

	for _, size := range []struct {
		name          string
		width, height int64
		drawer        bool
	}{
		{"phone", 390, 800, true},
		{"tablet", 820, 1100, true},
		{"desktop", 1280, 800, false},
	} {
		t.Run("layout on a "+size.name, func(t *testing.T) {
			tab.viewport(t, size.width, size.height)
			tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
			tab.waitFor(t, "the threads", `document.querySelectorAll(".thread[data-thread-id]:not([data-anchored='pending'])").length === 5`)

			if overflow := eval[float64](t, tab, `document.documentElement.scrollWidth - window.innerWidth`); overflow > 0 {
				t.Errorf("the page is %.0fpx wider than the screen", overflow)
			}
			toggleShown := eval[bool](t, tab, `getComputedStyle(document.getElementById("panel-toggle")).display !== "none"`)
			if toggleShown != size.drawer {
				t.Fatalf("comments button shown = %v, want %v", toggleShown, size.drawer)
			}
			if !size.drawer {
				checkNoOverlap(t, tab.cards(t))
				return
			}

			visible := `getComputedStyle(document.getElementById("panel")).visibility === "visible"`
			if eval[bool](t, tab, visible) {
				t.Error("the drawer should start closed")
			}
			if count := eval[string](t, tab, `document.getElementById("thread-count").textContent`); count != "5" {
				t.Errorf("the comments button counts %q threads, want 5", count)
			}
			eval[bool](t, tab, `(() => { document.getElementById("panel-toggle").click(); return true; })()`)
			tab.waitFor(t, "the drawer to open", visible+` && document.getElementById("panel").getBoundingClientRect().bottom <= window.innerHeight + 1`)
			inDrawer := tab.cards(t)
			checkNoOverlap(t, inDrawer)
			if inDrawer[0].Anchored != "false" {
				t.Errorf("the thread without a passage should be listed first: %+v", inDrawer[0])
			}
			eval[bool](t, tab, `(() => { document.getElementById("panel-close").click(); return true; })()`)
			tab.waitFor(t, "the drawer to close", "!("+visible+")")
		})
	}
}
