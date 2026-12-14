//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

var (
	actingUserAttr = regexp.MustCompile(`data-user-id="([0-9a-f-]{36})"`)
	otherUserAttr  = regexp.MustCompile(`name="user" value="([0-9a-f-]{36})"`)
)

// devUsers returns the ids of the default stand-in user and of the other
// one, read from a review page.
func devUsers(t *testing.T, reviewID string) (developer, reviewer string) {
	t.Helper()
	body := get(t, env(t, "BASE_URL")+"/reviews/"+reviewID).Body
	acting, other := actingUserAttr.FindStringSubmatch(body), otherUserAttr.FindStringSubmatch(body)
	if acting == nil || other == nil {
		t.Fatal("the review page does not name the two development users")
	}
	return acting[1], other[1]
}

// api sends a request to the app as one of the stand-in users. A body, if
// there is one, is sent as JSON.
func api(t *testing.T, method, path, user string, body any, headers ...string) response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, env(t, "BASE_URL")+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Cookie", "dev_user="+user)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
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

type apiComment struct {
	ID     string `json:"id"`
	Author *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"author"`
	Body     string `json:"body"`
	EditedAt string `json:"edited_at"`
	Deleted  bool   `json:"deleted"`
}

type apiThread struct {
	ID       string       `json:"id"`
	Comments []apiComment `json:"comments"`
}

func decodeThread(t *testing.T, resp response, wantCode int) apiThread {
	t.Helper()
	if resp.Code != wantCode {
		t.Fatalf("status %d, want %d: %s", resp.Code, wantCode, resp.Body)
	}
	var thread apiThread
	if err := json.Unmarshal([]byte(resp.Body), &thread); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	return thread
}

func TestCommentsAPI(t *testing.T) {
	reviewID, snapshotID := liveReview(t, commentFixtureURL)
	developer, reviewer := devUsers(t, reviewID)
	threadsPath := "/api/reviews/" + reviewID + "/threads"

	thread := decodeThread(t, api(t, http.MethodPost, threadsPath, developer, object{
		"snapshot_id": snapshotID, "target": target("Plain first line.", 1, 18), "body": "First.",
	}), http.StatusCreated)
	repliesPath := "/api/threads/" + thread.ID + "/comments"
	first := thread.Comments[0]

	listed := func(t *testing.T) []apiThread {
		t.Helper()
		var body struct {
			Threads []apiThread `json:"threads"`
		}
		resp := api(t, http.MethodGet, threadsPath, developer, nil)
		if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
			t.Fatalf("%v in %s", err, resp.Body)
		}
		return body.Threads
	}

	thread = decodeThread(t, api(t, http.MethodPost, repliesPath, reviewer, object{"body": " A reply. "}), http.StatusCreated)
	if len(thread.Comments) != 2 || thread.Comments[1].Body != "A reply." || thread.Comments[1].Author.Name != "Reviewer" ||
		thread.Comments[0].Author.Name != "Developer" {
		t.Fatalf("thread after a reply = %+v", thread)
	}
	reply := thread.Comments[1]

	t.Run("requests that are not acceptable", func(t *testing.T) {
		for name, c := range map[string]struct {
			method, path string
			body         any
			want         int
		}{
			"empty reply":               {http.MethodPost, repliesPath, object{"body": "  "}, http.StatusUnprocessableEntity},
			"reply with an extra field": {http.MethodPost, repliesPath, object{"body": "Hi", "author": developer}, http.StatusBadRequest},
			"reply to no thread":        {http.MethodPost, "/api/threads/" + reviewID + "/comments", object{"body": "Hi"}, http.StatusNotFound},
			"reply to a bad id":         {http.MethodPost, "/api/threads/nope/comments", object{"body": "Hi"}, http.StatusNotFound},
			"empty edit":                {http.MethodPatch, "/api/comments/" + first.ID, object{"body": ""}, http.StatusUnprocessableEntity},
			"edit of no comment":        {http.MethodPatch, "/api/comments/" + reviewID, object{"body": "Hi"}, http.StatusNotFound},
			"delete of no comment":      {http.MethodDelete, "/api/comments/" + reviewID, nil, http.StatusNotFound},
		} {
			if resp := api(t, c.method, c.path, developer, c.body); resp.Code != c.want {
				t.Errorf("%s: status %d, want %d: %s", name, resp.Code, c.want, resp.Body)
			}
		}
		if resp := postJSON(t, repliesPath, "text/plain", object{"body": "Hi"}); resp.Code != http.StatusUnsupportedMediaType {
			t.Errorf("reply as text/plain: status %d, want 415", resp.Code)
		}
	})

	t.Run("only the author can edit or delete a comment", func(t *testing.T) {
		if resp := api(t, http.MethodPatch, "/api/comments/"+first.ID, reviewer, object{"body": "Hijacked."}); resp.Code != http.StatusForbidden {
			t.Errorf("edit by someone else: status %d, want 403: %s", resp.Code, resp.Body)
		}
		if resp := api(t, http.MethodDelete, "/api/comments/"+first.ID, reviewer, nil); resp.Code != http.StatusForbidden {
			t.Errorf("delete by someone else: status %d, want 403: %s", resp.Code, resp.Body)
		}
		if resp := api(t, http.MethodDelete, "/api/comments/"+reply.ID, developer, nil); resp.Code != http.StatusForbidden {
			t.Errorf("delete of a reply by the thread's author: status %d, want 403: %s", resp.Code, resp.Body)
		}
		got := listed(t)
		if len(got) != 1 || len(got[0].Comments) != 2 || got[0].Comments[0].Body != "First." || got[0].Comments[1].Body != "A reply." {
			t.Errorf("refused requests changed the thread: %+v", got)
		}
	})

	t.Run("a request from another site is refused", func(t *testing.T) {
		resp := api(t, http.MethodDelete, "/api/comments/"+first.ID, developer, nil, "Sec-Fetch-Site", "cross-site")
		if resp.Code != http.StatusForbidden {
			t.Errorf("status %d, want 403", resp.Code)
		}
		if got := listed(t); len(got) != 1 || got[0].Comments[0].Deleted {
			t.Errorf("the comment was deleted anyway: %+v", got)
		}
	})

	t.Run("an author edits their comment", func(t *testing.T) {
		edited := decodeThread(t, api(t, http.MethodPatch, "/api/comments/"+reply.ID, reviewer, object{"body": "A better reply."}), http.StatusOK)
		if got := edited.Comments[1]; got.Body != "A better reply." || got.EditedAt == "" {
			t.Errorf("edited comment = %+v", got)
		}
		if got := listed(t)[0].Comments; got[1].Body != "A better reply." || got[1].EditedAt == "" || got[0].EditedAt != "" {
			t.Errorf("listed comments = %+v", got)
		}
	})

	t.Run("deleting the first comment leaves a placeholder while there are replies", func(t *testing.T) {
		left := decodeThread(t, api(t, http.MethodDelete, "/api/comments/"+first.ID, developer, nil), http.StatusOK)
		if len(left.Comments) != 2 || !left.Comments[0].Deleted || left.Comments[0].Body != "" || left.Comments[0].Author != nil {
			t.Errorf("thread = %+v", left)
		}
		if got := listed(t); len(got) != 1 || !got[0].Comments[0].Deleted || got[0].Comments[1].Body != "A better reply." {
			t.Errorf("listed = %+v", got)
		}
	})

	t.Run("deleting the last comment removes the thread", func(t *testing.T) {
		if resp := api(t, http.MethodDelete, "/api/comments/"+reply.ID, reviewer, nil); resp.Code != http.StatusNoContent {
			t.Fatalf("status %d, want 204: %s", resp.Code, resp.Body)
		}
		if got := listed(t); len(got) != 0 {
			t.Errorf("listed = %+v, want no threads", got)
		}
		if resp := api(t, http.MethodPost, repliesPath, developer, object{"body": "Hello?"}); resp.Code != http.StatusNotFound {
			t.Errorf("reply to the removed thread: status %d, want 404", resp.Code)
		}
	})

	t.Run("choosing who to act as", func(t *testing.T) {
		chooser := env(t, "BASE_URL") + "/dev/user"
		resp := do(t, http.MethodPost, chooser, url.Values{"user": {reviewer}, "review": {reviewID}})
		if resp.Code != http.StatusSeeOther || resp.Header.Get("Location") != "/reviews/"+reviewID {
			t.Errorf("status %d to %q", resp.Code, resp.Header.Get("Location"))
		}
		if cookie := resp.Header.Get("Set-Cookie"); !regexp.MustCompile(`^dev_user=` + reviewer + `;.*HttpOnly`).MatchString(cookie) {
			t.Errorf("Set-Cookie = %q", cookie)
		}
		if resp := do(t, http.MethodPost, chooser, url.Values{"user": {reviewID}}); resp.Code != http.StatusBadRequest {
			t.Errorf("unknown user: status %d, want 400", resp.Code)
		}
	})
}

// ---- In a browser -------------------------------------------------------

// highlighted reports whether a line of the comment fixture is painted with
// the highlight of an open thread.
func (tab *browserTab) highlighted(t *testing.T, line int) bool {
	t.Helper()
	return tab.highlight(t, line) == "open"
}

// highlight reports how a line of the comment fixture is painted: "open"
// for the yellow or orange of an open thread, "resolved" for the grey of a
// resolved one, or "none". The frame's document is out of the page's reach,
// so this looks at the pixels.
func (tab *browserTab) highlight(t *testing.T, line int) string {
	t.Helper()
	x, y := tab.line(t, line, 1)
	shot, err := chromedp.Call(tab.ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
		Clip: &page.Viewport{X: x, Y: y - 15, Width: 200, Height: 30, Scale: 1},
	})
	if err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(shot.Data))
	if err != nil {
		t.Fatalf("decode screenshot: %v", err)
	}
	bounds := img.Bounds()
	tinted, grey := 0, 0
	for py := bounds.Min.Y; py < bounds.Max.Y; py++ {
		for px := bounds.Min.X; px < bounds.Max.X; px++ {
			// A highlight is yellow or orange on the fixture's white page:
			// plenty of red, little blue.
			// The muted highlight of a resolved thread is a light grey.
			r, g, b, _ := img.At(px, py).RGBA()
			switch {
			case r>>8 > 220 && b>>8 < 200:
				tinted++
			case r == g && g == b && r>>8 > 200 && r>>8 < 250:
				grey++
			}
		}
	}
	switch area := bounds.Dx() * bounds.Dy(); {
	case tinted*3 > area:
		return "open"
	case grey*3 > area:
		return "resolved"
	default:
		return "none"
	}
}

// do runs a script in the page for its effect.
func (tab *browserTab) do(t *testing.T, script string) {
	t.Helper()
	eval[bool](t, tab, "(() => { "+script+"; return true; })()")
}

// write fills in the one open text form of the thread card and submits it.
func (tab *browserTab) write(t *testing.T, text string) {
	t.Helper()
	tab.waitFor(t, "a text form in the thread", `document.querySelectorAll(".thread[data-thread-id] textarea").length === 1`)
	tab.do(t, fmt.Sprintf(`const text = document.querySelector(".thread[data-thread-id] textarea");
		text.value = %q;
		text.form.requestSubmit()`, text))
}

type shownComment struct {
	Author  string `json:"author"`
	Body    string `json:"body"`
	Edited  bool   `json:"edited"`
	Deleted bool   `json:"deleted"`
	Mine    bool   `json:"mine"` // offers Edit and Delete
}

func (tab *browserTab) comments(t *testing.T) []shownComment {
	t.Helper()
	return eval[[]shownComment](t, tab, `[...document.querySelectorAll(".thread[data-thread-id] .comment")].map((el) => ({
		author: el.querySelector(".meta strong")?.textContent ?? "",
		body: el.querySelector(".body")?.textContent ?? "",
		edited: el.querySelector(".edited") !== null,
		deleted: el.classList.contains("deleted"),
		mine: el.querySelector(".edit") !== null && el.querySelector(".delete") !== null,
	}))`)
}

func TestRepliesEditAndDeleteInABrowser(t *testing.T) {
	reviewID, _ := liveReview(t, commentFixtureURL)
	tab := openBrowserTab(t)
	tab.viewport(t, 1280, 800)
	tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
	ready := func(name string) string {
		return fmt.Sprintf(`document.getElementById("panel")?.dataset.loaded === "true" &&
			document.querySelector("iframe#snapshot")?.dataset.sized === "true" &&
			document.getElementById("acting-as")?.textContent === %q`, name)
	}
	// actAs switches to the other stand-in user, which reloads the page.
	actAs := func(t *testing.T, name string) {
		t.Helper()
		tab.do(t, `document.querySelector(".dev-user button").click()`)
		tab.waitFor(t, "the page to reload as "+name, ready(name))
		tab.waitFor(t, "the thread to be placed", `document.querySelector('.thread[data-anchored="true"]') !== null`)
	}
	count := func(n int) string {
		return fmt.Sprintf(`document.querySelectorAll(".thread[data-thread-id] .comment").length === %d &&
			document.querySelector(".thread[data-thread-id] textarea") === null`, n)
	}
	check := func(t *testing.T, want ...shownComment) {
		t.Helper()
		got := tab.comments(t)
		if len(got) != len(want) {
			t.Fatalf("comments = %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("comment %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	}

	tab.waitFor(t, "the review to load", ready("Developer"))
	if tab.highlighted(t, 2) {
		t.Fatal("the line is highlighted before anyone has commented on it")
	}
	tab.selectLines(t, 2, 2)
	tab.comment(t, "The first comment.")
	if !tab.highlighted(t, 2) {
		t.Fatal("the commented line is not highlighted")
	}
	check(t, shownComment{Author: "Developer", Body: "The first comment.", Mine: true})

	t.Run("someone else replies, and can change only their own comment", func(t *testing.T) {
		actAs(t, "Reviewer")
		check(t, shownComment{Author: "Developer", Body: "The first comment."})

		tab.do(t, `document.querySelector(".reply-open").click()`)
		tab.write(t, "A reply.\n<i>Not italic</i>")
		tab.waitFor(t, "the reply", count(2))
		check(t,
			shownComment{Author: "Developer", Body: "The first comment."},
			shownComment{Author: "Reviewer", Body: "A reply.\n<i>Not italic</i>", Mine: true},
		)
		if markup := eval[int](t, tab, `document.querySelectorAll(".thread i").length`); markup != 0 {
			t.Error("a reply's text was rendered as HTML")
		}
		if focused := eval[bool](t, tab, `document.querySelector(".thread[data-thread-id]").classList.contains("focused")`); !focused {
			t.Error("the thread replied to should be the focused one")
		}
	})

	t.Run("an edited comment says so", func(t *testing.T) {
		tab.do(t, `document.querySelector(".edit").click()`)
		tab.waitFor(t, "the edit form with the comment's text",
			`document.querySelector(".thread[data-thread-id] textarea")?.value === "A reply.\n<i>Not italic</i>"`)
		tab.write(t, "A better reply.")
		tab.waitFor(t, "the edited comment", count(2)+` && document.querySelector(".edited") !== null`)
		check(t,
			shownComment{Author: "Developer", Body: "The first comment."},
			shownComment{Author: "Reviewer", Body: "A better reply.", Edited: true, Mine: true},
		)
	})

	t.Run("a form that is cancelled changes nothing", func(t *testing.T) {
		tab.do(t, `document.querySelector(".edit").click()`)
		tab.waitFor(t, "the edit form", `document.querySelector(".thread[data-thread-id] textarea") !== null`)
		tab.do(t, `document.querySelector(".thread[data-thread-id] textarea").value = "Thrown away.";
			document.querySelector(".thread[data-thread-id] .cancel").click()`)
		tab.do(t, `document.querySelector(".delete").click()`)
		tab.waitFor(t, "the question before deleting", `document.querySelector(".delete-confirm") !== null`)
		tab.do(t, `document.querySelector(".delete-cancel").click()`)
		tab.waitFor(t, "the forms to close", count(2)+` && document.querySelector(".delete-confirm") === null`)
		check(t,
			shownComment{Author: "Developer", Body: "The first comment."},
			shownComment{Author: "Reviewer", Body: "A better reply.", Edited: true, Mine: true},
		)
	})

	t.Run("a deleted first comment leaves a placeholder", func(t *testing.T) {
		actAs(t, "Developer")
		tab.do(t, `document.querySelector(".delete").click()`)
		tab.waitFor(t, "the question before deleting", `document.querySelector(".delete-confirm") !== null`)
		tab.do(t, `document.querySelector(".delete-confirm").click()`)
		tab.waitFor(t, "the placeholder", `document.querySelector(".comment.deleted") !== null`)
		want := []shownComment{
			{Body: "This comment was deleted.", Deleted: true},
			{Author: "Reviewer", Body: "A better reply.", Edited: true},
		}
		check(t, want...)
		if !tab.highlighted(t, 2) {
			t.Error("the thread still has a reply, but its highlight is gone")
		}

		tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
		tab.waitFor(t, "the page to reload", ready("Developer")+` && document.querySelector('.thread[data-anchored="true"]') !== null`)
		check(t, want...)
	})

	t.Run("the thread and its highlight go with the last comment", func(t *testing.T) {
		actAs(t, "Reviewer")
		tab.do(t, `document.querySelector(".delete").click()`)
		tab.waitFor(t, "the question before deleting", `document.querySelector(".delete-confirm") !== null`)
		tab.do(t, `document.querySelector(".delete-confirm").click()`)
		tab.waitFor(t, "the thread to go", `document.querySelectorAll(".thread").length === 0`)
		if hint := eval[bool](t, tab, `document.getElementById("panel-empty").hidden`); hint {
			t.Error("with no comments left, the panel should say how to make one")
		}
		if shown := eval[string](t, tab, `document.getElementById("thread-count").textContent`); shown != "0" {
			t.Errorf("thread count = %q, want 0", shown)
		}
		// The frame is told a moment after the card goes.
		for deadline := time.Now().Add(5 * time.Second); tab.highlighted(t, 2); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the thread is gone but its passage is still highlighted")
			}
		}

		tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
		tab.waitFor(t, "the page to reload", ready("Reviewer"))
		if cards := eval[int](t, tab, `document.querySelectorAll(".thread").length`); cards != 0 {
			t.Errorf("%d threads after a reload, want none", cards)
		}
	})
}
