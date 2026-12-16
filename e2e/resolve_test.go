//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

type apiResolvable struct {
	ID       string `json:"id"`
	AuthorID string `json:"author_id"`
	Status   string `json:"status"`
	Resolved *struct {
		By struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"by"`
		At time.Time `json:"at"`
	} `json:"resolved"`
}

func decodeResolvable(t *testing.T, resp response, wantCode int) apiResolvable {
	t.Helper()
	if resp.Code != wantCode {
		t.Fatalf("status %d, want %d: %s", resp.Code, wantCode, resp.Body)
	}
	var thread apiResolvable
	if err := json.Unmarshal([]byte(resp.Body), &thread); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	return thread
}

func TestResolveAPI(t *testing.T) {
	// The review is made by the shared owner, Developer.
	reviewID, snapshotID := liveReview(t, commentFixtureURL)
	developer, reviewer := members(t, reviewID)
	ownerAttr := regexp.MustCompile(`data-owner-id="([0-9a-f-]{36})"`).FindStringSubmatch(get(t, env(t, "BASE_URL")+"/reviews/"+reviewID).Body)
	if ownerAttr == nil {
		t.Fatal("the review page does not name its owner")
	}
	developerID := ownerAttr[1]
	threadsPath := "/api/reviews/" + reviewID + "/threads"
	start := func(t *testing.T, user string) apiResolvable {
		t.Helper()
		return decodeResolvable(t, api(t, http.MethodPost, threadsPath, user, object{
			"snapshot_id": snapshotID, "target": target("Plain first line.", 1, 18), "body": "A comment.",
		}), http.StatusCreated)
	}
	listed := func(t *testing.T, id string) apiResolvable {
		t.Helper()
		var body struct {
			Threads []apiResolvable `json:"threads"`
		}
		resp := api(t, http.MethodGet, threadsPath, developer, nil)
		if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
			t.Fatalf("%v in %s", err, resp.Body)
		}
		for _, thread := range body.Threads {
			if thread.ID == id {
				return thread
			}
		}
		t.Fatalf("thread %s is not listed", id)
		return apiResolvable{}
	}

	t.Run("the owner's thread: another reviewer is refused", func(t *testing.T) {
		thread := start(t, developer)
		if thread.Status != "open" || thread.Resolved != nil || thread.AuthorID != developerID {
			t.Fatalf("new thread = %+v", thread)
		}
		path := "/api/threads/" + thread.ID

		resp := api(t, http.MethodPost, path+"/resolve", reviewer, nil)
		if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body, "owner of the review") {
			t.Errorf("resolve by another reviewer: status %d %s", resp.Code, resp.Body)
		}
		if got := listed(t, thread.ID); got.Status != "open" {
			t.Errorf("thread = %+v, want it still open", got)
		}

		resolved := decodeResolvable(t, api(t, http.MethodPost, path+"/resolve", developer, nil), http.StatusOK)
		if resolved.Status != "resolved" || resolved.Resolved == nil || resolved.Resolved.By.Name != "Developer" ||
			time.Since(resolved.Resolved.At) > time.Minute {
			t.Errorf("resolved thread = %+v", resolved)
		}
		if got := listed(t, thread.ID); got.Status != "resolved" || got.Resolved == nil || got.Resolved.By.ID != developerID {
			t.Errorf("listed thread = %+v", got)
		}

		if resp := api(t, http.MethodPost, path+"/reopen", reviewer, nil); resp.Code != http.StatusForbidden {
			t.Errorf("reopen by another reviewer: status %d %s", resp.Code, resp.Body)
		}
		if resp := api(t, http.MethodPost, path+"/comments", reviewer, object{"body": "One more thing."}); resp.Code != http.StatusUnprocessableEntity {
			t.Errorf("reply to a resolved thread: status %d %s", resp.Code, resp.Body)
		}
		if got := listed(t, thread.ID); got.Status != "resolved" {
			t.Errorf("thread = %+v, want it still resolved", got)
		}

		reopened := decodeResolvable(t, api(t, http.MethodPost, path+"/reopen", developer, nil), http.StatusOK)
		if reopened.Status != "open" || reopened.Resolved != nil {
			t.Errorf("reopened thread = %+v", reopened)
		}
	})

	t.Run("a reviewer's thread: its author and the owner both may", func(t *testing.T) {
		thread := start(t, reviewer)
		path := "/api/threads/" + thread.ID
		resolved := decodeResolvable(t, api(t, http.MethodPost, path+"/resolve", reviewer, nil), http.StatusOK)
		if resolved.Resolved == nil || resolved.Resolved.By.Name != "Reviewer" {
			t.Errorf("resolved by its author = %+v", resolved)
		}
		decodeResolvable(t, api(t, http.MethodPost, path+"/reopen", developer, nil), http.StatusOK)
		resolved = decodeResolvable(t, api(t, http.MethodPost, path+"/resolve", developer, nil), http.StatusOK)
		if resolved.Resolved == nil || resolved.Resolved.By.Name != "Developer" {
			t.Errorf("resolved by the owner = %+v", resolved)
		}
		decodeResolvable(t, api(t, http.MethodPost, path+"/reopen", reviewer, nil), http.StatusOK)
	})

	t.Run("requests that are not acceptable", func(t *testing.T) {
		thread := start(t, developer)
		for name, path := range map[string]string{
			"no such thread": "/api/threads/" + reviewID + "/resolve",
			"bad id":         "/api/threads/nope/reopen",
		} {
			if resp := api(t, http.MethodPost, path, developer, nil); resp.Code != http.StatusNotFound {
				t.Errorf("%s: status %d, want 404", name, resp.Code)
			}
		}
		resp := api(t, http.MethodPost, "/api/threads/"+thread.ID+"/resolve", developer, nil, "Sec-Fetch-Site", "cross-site")
		if resp.Code != http.StatusForbidden {
			t.Errorf("from another site: status %d, want 403", resp.Code)
		}
		if got := listed(t, thread.ID); got.Status != "open" {
			t.Errorf("a request from another site resolved the thread: %+v", got)
		}
	})
}

func TestResolveAndReopenInABrowser(t *testing.T) {
	reviewID, _ := liveReview(t, commentFixtureURL)
	owner, reviewer := team(t)
	members(t, reviewID)
	tab := openBrowserTab(t)
	tab.viewport(t, 1280, 800)
	// open signs the browser in as the person named and loads the review.
	open := func(t *testing.T, name string) {
		t.Helper()
		tab.signIn(t, map[string]person{owner.Name: owner, reviewer.Name: reviewer}[name])
		tab.navigate(t, appOriginInDocker+"/reviews/"+reviewID)
		tab.waitFor(t, "the review to load as "+name, fmt.Sprintf(`document.getElementById("panel")?.dataset.loaded === "true" &&
			document.querySelector("iframe#snapshot")?.dataset.sized === "true" &&
			document.getElementById("signed-in-as")?.textContent === %q`, name))
	}
	type state struct {
		Cards        int    `json:"cards"`
		Resolved     int    `json:"resolved"` // cards shown in the resolved style
		Note         string `json:"note"`
		Buttons      string `json:"buttons"`
		ToggleHidden bool   `json:"toggleHidden"`
		ToggleText   string `json:"toggleText"`
		Count        string `json:"count"`
	}
	look := func(t *testing.T) state {
		t.Helper()
		return eval[state](t, tab, `(() => ({
			cards: document.querySelectorAll(".thread[data-thread-id]").length,
			resolved: document.querySelectorAll(".thread.resolved").length,
			note: document.querySelector(".resolution")?.textContent ?? "",
			buttons: [...document.querySelectorAll(".thread-actions button")].map((b) => b.textContent).join(" "),
			toggleHidden: document.getElementById("resolved-toggle").hidden,
			toggleText: document.getElementById("resolved-toggle").textContent.trim().replace(/\s+/g, " "),
			count: document.getElementById("thread-count").textContent,
		}))()`)
	}
	// paint waits for a line of the page to be painted a given way.
	paint := func(t *testing.T, want string) {
		t.Helper()
		got := ""
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if got = tab.highlight(t, 2); got == want {
				return
			}
		}
		t.Errorf("the passage is painted %q, want %q", got, want)
	}
	showResolved := func(t *testing.T) {
		t.Helper()
		tab.do(t, `document.getElementById("show-resolved").click()`)
	}

	open(t, "Developer")
	tab.selectLines(t, 2, 2)
	tab.comment(t, "Is this line needed?")
	paint(t, "open")
	if got := look(t); got.Cards != 1 || got.Resolved != 0 || got.Buttons != "Reply Resolve" || !got.ToggleHidden || got.Count != "1" {
		t.Fatalf("with one open thread: %+v", got)
	}

	t.Run("resolving hides the thread and its highlight", func(t *testing.T) {
		tab.do(t, `document.querySelector(".resolve").click()`)
		tab.waitFor(t, "the thread to go", `document.querySelectorAll(".thread").length === 0`)
		paint(t, "none")
		if got := look(t); got.ToggleHidden || got.ToggleText != "Show resolved (1)" || got.Count != "0" {
			t.Errorf("after resolving: %+v", got)
		}
	})

	t.Run("the toggle shows it, looking settled, with who resolved it and when", func(t *testing.T) {
		showResolved(t)
		tab.waitFor(t, "the resolved thread", `document.querySelector('.thread.resolved[data-anchored="true"]') !== null`)
		paint(t, "resolved")
		got := look(t)
		if got.Cards != 1 || got.Resolved != 1 || got.Buttons != "Reopen" {
			t.Errorf("shown resolved thread: %+v", got)
		}
		// The time is in the browser's words; the year is enough to see it is there.
		if year := fmt.Sprint(time.Now().Year()); !strings.HasPrefix(got.Note, "Resolved by Developer · ") || !strings.Contains(got.Note, year) {
			t.Errorf("note = %q, want who resolved it and when", got.Note)
		}
		style := eval[[]string](t, tab, `(() => {
			const s = getComputedStyle(document.querySelector(".thread.resolved"));
			return [s.borderTopStyle, s.backgroundColor];
		})()`)
		if style[0] != "dashed" || style[1] == "rgb(255, 255, 255)" {
			t.Errorf("a resolved card looks like an open one: %v", style)
		}

		showResolved(t)
		tab.waitFor(t, "the thread to be hidden again", `document.querySelectorAll(".thread").length === 0`)
		paint(t, "none")
	})

	t.Run("it is hidden after a reload, and another reviewer cannot reopen it", func(t *testing.T) {
		open(t, "Reviewer")
		if got := look(t); got.Cards != 0 || got.ToggleText != "Show resolved (1)" {
			t.Fatalf("after a reload: %+v", got)
		}
		paint(t, "none")
		showResolved(t)
		tab.waitFor(t, "the resolved thread", `document.querySelector('.thread.resolved[data-anchored="true"]') !== null`)
		if got := look(t); got.Buttons != "" {
			t.Errorf("another reviewer is offered %q on a resolved thread, want nothing", got.Buttons)
		}
	})

	t.Run("reopening brings it back", func(t *testing.T) {
		open(t, "Developer")
		showResolved(t)
		tab.waitFor(t, "the resolved thread", `document.querySelector('.thread.resolved[data-anchored="true"]') !== null`)
		tab.do(t, `document.querySelector(".reopen").click()`)
		tab.waitFor(t, "the thread to be open", `document.querySelector('.thread[data-thread-id]:not(.resolved)') !== null`)
		paint(t, "open")
		if got := look(t); got.Cards != 1 || got.Resolved != 0 || got.Note != "" || got.Buttons != "Reply Resolve" || !got.ToggleHidden || got.Count != "1" {
			t.Errorf("after reopening: %+v", got)
		}
	})

	t.Run("a reviewer's own thread is theirs to resolve, and the owner's too", func(t *testing.T) {
		open(t, "Reviewer")
		tab.waitFor(t, "the open thread", `document.querySelector('.thread[data-anchored="true"]') !== null`)
		if got := look(t); got.Buttons != "Reply" {
			t.Errorf("another reviewer is offered %q on the owner's thread, want only Reply", got.Buttons)
		}
		tab.selectLines(t, 0, 0)
		tab.comment(t, "My own thread.")
		// The new thread is higher up the page, so its card comes first.
		if got := look(t); got.Buttons != "Reply Resolve Reply" {
			t.Errorf("buttons = %q, want Resolve on the reviewer's own thread only", got.Buttons)
		}
		open(t, "Developer")
		tab.waitFor(t, "both threads", `document.querySelectorAll('.thread[data-anchored="true"]').length === 2`)
		if got := look(t); got.Buttons != "Reply Resolve Reply Resolve" {
			t.Errorf("buttons = %q, want Resolve on both threads for the owner", got.Buttons)
		}
	})
}
