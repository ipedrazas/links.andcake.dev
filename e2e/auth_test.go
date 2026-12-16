//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A stranger pastes a page, gives an address and a name, follows the link
// in their email and lands in their review.
func TestSignUpByStartingAReview(t *testing.T) {
	base := env(t, "BASE_URL")
	email := unique("Ana")

	start := anonymous(t, http.MethodGet, base+"/", nil)
	for _, want := range []string{`name="url"`, `name="email"`, `name="name"`, `href="/signin"`} {
		if !strings.Contains(start.Body, want) {
			t.Errorf("the start page for a visitor lacks %q", want)
		}
	}

	resp := anonymous(t, http.MethodPost, base+"/reviews", url.Values{
		"url": {fixtureURL}, "email": {email}, "name": {"Ana María"},
	})
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body, "Check your email") || !strings.Contains(resp.Body, email) {
		t.Fatalf("starting a review: status %d\n%s", resp.Code, resp.Body)
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Error("a session was started before the address was proved")
	}
	link := mailedLink(t, email)

	t.Run("opening the link signs nobody in and can be done again", func(t *testing.T) {
		for range 2 {
			page := anonymous(t, http.MethodGet, base+link, nil)
			if page.Code != http.StatusOK || !strings.Contains(page.Body, `id="confirm"`) || !strings.Contains(page.Body, email) {
				t.Fatalf("link page: status %d\n%s", page.Code, page.Body)
			}
			if page.Header.Get("Set-Cookie") != "" {
				t.Error("opening the link set a cookie")
			}
			if page.Header.Get("Cache-Control") != "no-store" || page.Header.Get("Referrer-Policy") != "same-origin" {
				t.Errorf("link page headers = %v", page.Header)
			}
		}
	})

	token := strings.TrimPrefix(link, "/auth/verify?token=")
	confirmed := anonymous(t, http.MethodPost, base+"/auth/verify", url.Values{"token": {token}})
	location := confirmed.Header.Get("Location")
	if confirmed.Code != http.StatusSeeOther || !strings.HasPrefix(location, "/reviews/") {
		t.Fatalf("confirming: status %d to %q\n%s", confirmed.Code, location, confirmed.Body)
	}
	cookie := confirmed.Header.Get("Set-Cookie")
	match := sessionInCookie.FindStringSubmatch(cookie)
	if match == nil {
		t.Fatalf("Set-Cookie = %q", cookie)
	}
	session := match[1]
	// Max-Age makes the cookie outlive the browser window: 30 days.
	for _, want := range []string{"Path=/", "Max-Age=2592000", "HttpOnly", "SameSite=Lax"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("Set-Cookie %q lacks %s", cookie, want)
		}
	}

	t.Run("the review they asked for has started and is theirs", func(t *testing.T) {
		page := send(t, http.MethodGet, base+location, session, nil)
		if page.Code != http.StatusOK || !strings.Contains(page.Body, `href="`+fixtureURL+`"`) ||
			!strings.Contains(page.Body, `<strong id="signed-in-as">Ana María</strong>`) {
			t.Errorf("review page: status %d\n%s", page.Code, page.Body)
		}
		home := send(t, http.MethodGet, base+"/", session, nil)
		if !strings.Contains(home.Body, `href="`+location+`"`) || strings.Contains(home.Body, `name="email"`) {
			t.Errorf("the start page of someone signed in should list their review and not ask who they are:\n%s", home.Body)
		}
	})

	t.Run("the link works once", func(t *testing.T) {
		again := anonymous(t, http.MethodPost, base+"/auth/verify", url.Values{"token": {token}})
		if again.Code != http.StatusGone || again.Header.Get("Set-Cookie") != "" || !strings.Contains(again.Body, `href="/signin"`) {
			t.Errorf("second use: status %d, cookie %q", again.Code, again.Header.Get("Set-Cookie"))
		}
		if page := anonymous(t, http.MethodGet, base+link, nil); page.Code != http.StatusGone || strings.Contains(page.Body, `id="confirm"`) {
			t.Errorf("opening a used link: status %d", page.Code)
		}
	})

	t.Run("a link that was never sent does not work", func(t *testing.T) {
		for _, bad := range []string{"", "nonsense", strings.Repeat("A", 43)} {
			if resp := anonymous(t, http.MethodPost, base+"/auth/verify", url.Values{"token": {bad}}); resp.Code != http.StatusGone {
				t.Errorf("token %q: status %d, want 410", bad, resp.Code)
			}
		}
	})

	t.Run("an expired link does not work", func(t *testing.T) {
		resp := anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {email}})
		if resp.Code != http.StatusOK {
			t.Fatalf("status %d", resp.Code)
		}
		waitForMail(t, email, 2)
		expired := mailedLink(t, email)
		database(t, `UPDATE login_tokens SET expires_at = now() - interval '1 second'
			WHERE used_at IS NULL AND user_id = (SELECT id FROM users WHERE email = $1)`, email)
		if page := anonymous(t, http.MethodGet, base+expired, nil); page.Code != http.StatusGone {
			t.Errorf("opening an expired link: status %d, want 410", page.Code)
		}
		token := strings.TrimPrefix(expired, "/auth/verify?token=")
		if resp := anonymous(t, http.MethodPost, base+"/auth/verify", url.Values{"token": {token}}); resp.Code != http.StatusGone {
			t.Errorf("using an expired link: status %d, want 410", resp.Code)
		}
	})

	t.Run("signing out ends the session", func(t *testing.T) {
		out := send(t, http.MethodPost, base+"/auth/signout", session, url.Values{})
		if out.Code != http.StatusSeeOther || !strings.Contains(out.Header.Get("Set-Cookie"), sessionCookie+"=;") ||
			!strings.Contains(out.Header.Get("Set-Cookie"), "Max-Age=0") {
			t.Errorf("sign out: status %d, Set-Cookie %q", out.Code, out.Header.Get("Set-Cookie"))
		}
		// The cookie a browser might still hold is no use any more.
		if page := send(t, http.MethodGet, base+location, session, nil); page.Code != http.StatusSeeOther || page.Header.Get("Location") != "/signin" {
			t.Errorf("review page after signing out: status %d to %q", page.Code, page.Header.Get("Location"))
		}
		status := api(t, http.MethodGet, "/api"+location+"/snapshot", session, nil)
		if status.Code != http.StatusUnauthorized {
			t.Errorf("API after signing out: status %d, want 401", status.Code)
		}
	})
}

func TestWhatAVisitorTypesIsChecked(t *testing.T) {
	base := env(t, "BASE_URL")
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"bad page":   {url.Values{"url": {"http://localhost/"}, "email": {unique("a")}, "name": {"Ana"}}, `id="url-error"`},
		"no email":   {url.Values{"url": {fixtureURL}, "name": {"Ana"}}, `id="email-error"`},
		"bad email":  {url.Values{"url": {fixtureURL}, "email": {"ana"}, "name": {"Ana"}}, `id="email-error"`},
		"no name":    {url.Values{"url": {fixtureURL}, "email": {unique("a")}}, `id="name-error"`},
		"blank name": {url.Values{"url": {fixtureURL}, "email": {unique("a")}, "name": {"   "}}, `id="name-error"`},
		"name of 81": {url.Values{"url": {fixtureURL}, "email": {unique("a")}, "name": {strings.Repeat("x", 81)}}, `id="name-error"`},
	} {
		resp := anonymous(t, http.MethodPost, base+"/reviews", c.form)
		if resp.Code != http.StatusUnprocessableEntity || !strings.Contains(resp.Body, c.want) {
			t.Errorf("%s: status %d, want 422 with %s", name, resp.Code, c.want)
		}
		// What they typed is still there to correct.
		if page := c.form.Get("url"); !strings.Contains(resp.Body, `value="`+page+`"`) {
			t.Errorf("%s: the form lost the page address", name)
		}
	}
	if resp := anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {"not an address"}}); resp.Code != http.StatusUnprocessableEntity {
		t.Errorf("sign-in with a bad address: status %d, want 422", resp.Code)
	}
}

// Asking for a link must not reveal whether an address has an account.
func TestAskingForALinkSaysTheSameForAnyAddress(t *testing.T) {
	base := env(t, "BASE_URL")
	owner, _ := team(t)
	stranger := unique("nobody")
	before := mailCount(t, owner.Email)

	unknown := anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {stranger}})
	known := anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {owner.Email}})
	if unknown.Code != http.StatusOK || known.Code != http.StatusOK {
		t.Fatalf("status %d for an unknown address, %d for a known one", unknown.Code, known.Code)
	}
	if strings.ReplaceAll(unknown.Body, stranger, "X") != strings.ReplaceAll(known.Body, owner.Email, "X") {
		t.Errorf("the pages differ:\n%s\n---\n%s", unknown.Body, known.Body)
	}
	if unknown.Header.Get("Set-Cookie") != "" || known.Header.Get("Set-Cookie") != "" {
		t.Error("asking for a link set a cookie")
	}

	// The known address gets its link. It was asked for second, so by the
	// time it arrives the other request has been dealt with too.
	waitForMail(t, owner.Email, before+1)
	time.Sleep(time.Second)
	if n := mailCount(t, stranger); n != 0 {
		t.Errorf("%d emails went to an address with no account", n)
	}

	// The shared owner's sessions are untouched by a link nobody used.
	if page := get(t, base+"/"); !strings.Contains(page.Body, `id="signed-in-as"`) {
		t.Error("asking for a new link signed the owner out")
	}
}

func TestLinkRequestsAreLimitedPerAddress(t *testing.T) {
	base := env(t, "BASE_URL")
	email := unique("eager")
	for i := range 5 {
		if resp := anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {email}}); resp.Code != http.StatusOK {
			t.Fatalf("request %d: status %d", i+1, resp.Code)
		}
	}
	// Starting a review asks for a link too, and counts the same.
	for name, resp := range map[string]response{
		"sign in":        anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {strings.ToUpper(email)}}),
		"start a review": anonymous(t, http.MethodPost, base+"/reviews", url.Values{"url": {fixtureURL}, "email": {email}, "name": {"Eager"}}),
	} {
		if resp.Code != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" || !strings.Contains(resp.Body, "Too many") {
			t.Errorf("%s, over the limit: status %d, Retry-After %q", name, resp.Code, resp.Header.Get("Retry-After"))
		}
	}
	if resp := anonymous(t, http.MethodPost, base+"/auth/links", url.Values{"email": {unique("other")}}); resp.Code != http.StatusOK {
		t.Errorf("another address: status %d, want 200", resp.Code)
	}
}

func TestSignInRequestsFromAnotherSiteAreRefused(t *testing.T) {
	base := env(t, "BASE_URL")
	owner, _ := team(t)
	for path, form := range map[string]url.Values{
		"/auth/links":   {"email": {owner.Email}},
		"/auth/verify":  {"token": {strings.Repeat("A", 43)}},
		"/auth/signout": {},
		"/reviews":      {"url": {fixtureURL}},
	} {
		for _, header := range [][2]string{{"Sec-Fetch-Site", "cross-site"}, {"Origin", "https://evil.example"}} {
			resp := send(t, http.MethodPost, base+path, owner.Session, form, header[0], header[1])
			if resp.Code != http.StatusForbidden {
				t.Errorf("POST %s with %s: status %d, want 403", path, header[0], resp.Code)
			}
		}
	}
	if page := get(t, base+"/"); !strings.Contains(page.Body, `id="signed-in-as"`) {
		t.Error("a request from another site signed the owner out")
	}
}

// Until people can be invited, a review is its owner's alone.
func TestAReviewIsOnlyOpenToItsMembers(t *testing.T) {
	base := env(t, "BASE_URL")
	reviewID, snapshotID := liveReview(t, commentFixtureURL)
	owner, other := team(t)
	threads := "/api/reviews/" + reviewID + "/threads"
	thread := decodeThread(t, api(t, http.MethodPost, threads, owner.Session, object{
		"snapshot_id": snapshotID, "target": target("Plain first line.", 1, 18), "body": "Mine.",
	}), http.StatusCreated)
	comment := thread.Comments[0].ID

	requests := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/reviews/" + reviewID + "/snapshot", nil},
		{http.MethodGet, threads, nil},
		{http.MethodPost, threads, object{"snapshot_id": snapshotID, "target": target("Plain first line.", 1, 18), "body": "Hi"}},
		{http.MethodPost, "/api/threads/" + thread.ID + "/comments", object{"body": "Hi"}},
		{http.MethodPost, "/api/threads/" + thread.ID + "/resolve", nil},
		{http.MethodPost, "/api/threads/" + thread.ID + "/reopen", nil},
		{http.MethodPatch, "/api/comments/" + comment, object{"body": "Hi"}},
		{http.MethodDelete, "/api/comments/" + comment, nil},
	}
	pages := []struct {
		method, path string
		form         url.Values
	}{
		{http.MethodGet, "/reviews/" + reviewID, nil},
		{http.MethodPost, "/reviews/" + reviewID + "/accept", url.Values{"snapshot": {snapshotID}}},
		{http.MethodPost, "/reviews/" + reviewID + "/snapshots", url.Values{}},
	}

	t.Run("someone else with an account is told it does not exist", func(t *testing.T) {
		for _, r := range requests {
			if resp := api(t, r.method, r.path, other.Session, r.body); resp.Code != http.StatusNotFound {
				t.Errorf("%s %s: status %d, want 404", r.method, r.path, resp.Code)
			}
		}
		for _, p := range pages {
			if resp := send(t, p.method, base+p.path, other.Session, p.form); resp.Code != http.StatusNotFound {
				t.Errorf("%s %s: status %d, want 404", p.method, p.path, resp.Code)
			}
		}
		if home := send(t, http.MethodGet, base+"/", other.Session, nil); strings.Contains(home.Body, reviewID) {
			t.Error("the review is listed on someone else's start page")
		}
	})

	t.Run("a visitor who is not signed in is asked to sign in", func(t *testing.T) {
		for _, r := range requests {
			resp := api(t, r.method, r.path, "", r.body)
			if resp.Code != http.StatusUnauthorized || !strings.Contains(resp.Body, `"error"`) {
				t.Errorf("%s %s: status %d %s, want 401", r.method, r.path, resp.Code, resp.Body)
			}
		}
		for _, p := range pages {
			resp := anonymous(t, p.method, base+p.path, p.form)
			if resp.Code != http.StatusSeeOther || resp.Header.Get("Location") != "/signin" || strings.Contains(resp.Body, "iframe") {
				t.Errorf("%s %s: status %d to %q, want a redirect to /signin", p.method, p.path, resp.Code, resp.Header.Get("Location"))
			}
		}
		// A made-up session is no better than none.
		forged := strings.Repeat("A", 43)
		if resp := api(t, http.MethodGet, threads, forged, nil); resp.Code != http.StatusUnauthorized {
			t.Errorf("forged session: status %d, want 401", resp.Code)
		}
	})

	t.Run("nothing changed", func(t *testing.T) {
		resp := api(t, http.MethodGet, threads, owner.Session, nil)
		if !strings.Contains(resp.Body, `"body":"Mine."`) || strings.Contains(resp.Body, `"body":"Hi"`) ||
			strings.Contains(resp.Body, `"status":"resolved"`) {
			t.Errorf("threads after the attempts: %s", resp.Body)
		}
		if page := get(t, base+"/reviews/"+reviewID); !strings.Contains(page.Body, `data-snapshot-id="`+snapshotID+`"`) {
			t.Error("the snapshot was replaced")
		}
	})
}

// The whole way in, as a person does it: the form, the email, the button.
func TestSignUpInABrowser(t *testing.T) {
	email := unique("browser")
	tab := openBrowserTab(t)
	tab.signIn(t, person{}) // a browser nobody is signed in on
	tab.viewport(t, 1280, 800)
	tab.navigate(t, appOriginInDocker+"/")
	tab.waitFor(t, "the start form", `document.getElementById("email") !== null`)

	tab.do(t, fmt.Sprintf(`(() => {
		document.getElementById("url").value = %q;
		document.getElementById("email").value = %q;
		document.getElementById("name").value = "Browser Person";
		document.querySelector("form.start-form").requestSubmit();
	})()`, commentFixtureURL, email))
	tab.waitFor(t, "the check-your-email page", fmt.Sprintf(`document.getElementById("message")?.textContent.includes(%q)`, email))

	tab.navigate(t, appOriginInDocker+mailedLink(t, email))
	tab.waitFor(t, "the confirm button", `document.getElementById("confirm") !== null`)
	tab.do(t, `document.getElementById("confirm").click()`)

	// The review they asked for was started by confirming; its capture
	// finishes and the page shows the preview by itself.
	tab.waitFor(t, "the review, signed in",
		`location.pathname.startsWith("/reviews/") && document.getElementById("signed-in-as")?.textContent === "Browser Person"`)
	waitFor(t, tab.ctx, "the preview of the captured page", `document.getElementById("accept") !== null`)

	// The session is the browser's own now: another page knows them too.
	tab.navigate(t, appOriginInDocker+"/")
	tab.waitFor(t, "the start page listing their review",
		`document.getElementById("signed-in-as")?.textContent === "Browser Person" &&
		 document.querySelectorAll(".your-reviews li a").length === 1 && document.getElementById("email") === null`)

	tab.do(t, `document.querySelector(".account button").click()`)
	tab.waitFor(t, "the start page of a visitor after signing out",
		`document.getElementById("email") !== null && document.getElementById("signed-in-as") === null`)
}
