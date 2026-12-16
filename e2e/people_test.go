//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// sessionCookie is the session cookie's name over plain HTTP, which is how
// the tests reach the app.
const sessionCookie = "session"

// person is someone with an account, and a session if they are signed in.
type person struct {
	Name, Email, Session string
}

// unique returns an address nobody has used, so that runs against the same
// stack do not meet each other's accounts or rate limits.
func unique(name string) string {
	random := make([]byte, 6)
	_, _ = rand.Read(random)
	return strings.ToLower(name) + "-" + hex.EncodeToString(random) + "@example.test"
}

// database runs a statement in the stack's database. The tests use it for
// what the app has no screen for yet: accounts made without starting a
// review, and reviewers on a review.
func database(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, env(t, "DATABASE_URL"))
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test helper
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

var linkInMail = regexp.MustCompile(regexp.QuoteMeta(appOriginInDocker) + `(/auth/verify\?token=[A-Za-z0-9_-]{43})\s`)

// mailedLink waits for an email to the address and returns the path of the
// sign-in link in the newest one.
func mailedLink(t *testing.T, email string) string {
	t.Helper()
	text := waitForMail(t, email, 1)
	match := linkInMail.FindStringSubmatch(text)
	if match == nil {
		t.Fatalf("no sign-in link in the email to %s:\n%s", email, text)
	}
	return match[1]
}

// mailCount returns how many emails the address has been sent.
func mailCount(t *testing.T, email string) int {
	t.Helper()
	return len(mailIDs(t, email))
}

func mailIDs(t *testing.T, email string) []string {
	t.Helper()
	query := url.Values{"query": {`to:"` + email + `"`}}
	resp := anonymous(t, http.MethodGet, env(t, "MAILPIT_URL")+"/api/v1/search?"+query.Encode(), nil)
	var found struct {
		Messages []struct{ ID string }
	}
	if err := json.Unmarshal([]byte(resp.Body), &found); err != nil {
		t.Fatalf("mail search answered %d %q: %v", resp.Code, resp.Body, err)
	}
	ids := make([]string, len(found.Messages))
	for i, message := range found.Messages {
		ids[i] = message.ID // newest first
	}
	return ids
}

// waitForMail waits until the address has been sent at least so many
// emails and returns the text of the newest.
func waitForMail(t *testing.T, email string, atLeast int) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if ids := mailIDs(t, email); len(ids) >= atLeast {
			resp := anonymous(t, http.MethodGet, env(t, "MAILPIT_URL")+"/api/v1/message/"+ids[0], nil)
			var message struct{ Text string }
			if err := json.Unmarshal([]byte(resp.Body), &message); err != nil {
				t.Fatalf("mail answered %d %q: %v", resp.Code, resp.Body, err)
			}
			return message.Text
		}
		if time.Now().After(deadline) {
			t.Fatalf("no email to %s after 30 seconds", email)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

var sessionInCookie = regexp.MustCompile(`^` + sessionCookie + `=([A-Za-z0-9_-]{43});`)

// confirm follows a sign-in link through its confirm step and returns the
// session it starts and where the app sends the person next.
func confirm(t *testing.T, linkPath string) (session, next string) {
	t.Helper()
	token := strings.TrimPrefix(linkPath, "/auth/verify?token=")
	resp := anonymous(t, http.MethodPost, env(t, "BASE_URL")+"/auth/verify", url.Values{"token": {token}})
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("confirming a sign-in link: status %d %q", resp.Code, resp.Body)
	}
	match := sessionInCookie.FindStringSubmatch(resp.Header.Get("Set-Cookie"))
	if match == nil {
		t.Fatalf("no session in Set-Cookie %q", resp.Header.Get("Set-Cookie"))
	}
	return match[1], resp.Header.Get("Location")
}

// account makes an account without starting a review, and signs it in the
// way a returning person does: by asking for a link.
func account(t *testing.T, name string) person {
	t.Helper()
	who := person{Name: name, Email: unique(name)}
	database(t, `INSERT INTO users (email, display_name) VALUES ($1, $2)`, who.Email, who.Name)
	resp := anonymous(t, http.MethodPost, env(t, "BASE_URL")+"/auth/links", url.Values{"email": {who.Email}})
	if resp.Code != http.StatusOK {
		t.Fatalf("asking for a sign-in link: status %d %q", resp.Code, resp.Body)
	}
	who.Session, _ = confirm(t, mailedLink(t, who.Email))
	return who
}

var shared struct {
	once            sync.Once
	owner, reviewer person
}

// team returns the two people most tests act as: the owner of the reviews
// the helpers create, and someone else. They sign in once per run.
func team(t *testing.T) (owner, reviewer person) {
	t.Helper()
	shared.once.Do(func() {
		shared.owner = account(t, "Developer")
		shared.reviewer = account(t, "Reviewer")
	})
	if shared.owner.Session == "" || shared.reviewer.Session == "" {
		t.Fatal("an earlier test failed to sign the shared people in")
	}
	return shared.owner, shared.reviewer
}

// members makes the second person of the team a reviewer on a review, and
// returns the sessions of both. Inviting people comes in a later phase;
// until then the tests add the reviewer directly.
func members(t *testing.T, reviewID string) (owner, reviewer string) {
	t.Helper()
	first, second := team(t)
	database(t, `INSERT INTO members (review_id, user_id, role, joined_at)
		SELECT $1, id, 'reviewer', now() FROM users WHERE email = $2
		ON CONFLICT DO NOTHING`, reviewID, second.Email)
	return first.Session, second.Session
}
