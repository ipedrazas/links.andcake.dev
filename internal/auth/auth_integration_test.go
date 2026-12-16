//go:build integration

package auth_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ipedrazas/links.andcake.dev/internal/auth"
	"github.com/ipedrazas/links.andcake.dev/internal/jobs"
	"github.com/ipedrazas/links.andcake.dev/internal/mail"
	"github.com/ipedrazas/links.andcake.dev/internal/testdb"
)

// directQueue does at once what the worker would do later.
type directQueue struct {
	service  *auth.Service
	requests []jobs.LoginLinkArgs
}

func (q *directQueue) EnqueueLoginLink(ctx context.Context, request jobs.LoginLinkArgs) error {
	q.requests = append(q.requests, request)
	return q.service.SendLink(ctx, request)
}

type fixture struct {
	pool    *pgxpool.Pool
	service *auth.Service
	queue   *directQueue
	outbox  *mail.Memory
}

func setup(t *testing.T, limits auth.Limits) *fixture {
	t.Helper()
	f := &fixture{pool: testdb.New(t), queue: &directQueue{}, outbox: &mail.Memory{}}
	f.service = auth.NewService(f.pool, auth.Options{
		Queue: f.queue, Mail: f.outbox, AppOrigin: "https://app.example", Limits: limits,
	})
	f.queue.service = f.service
	return f
}

var linkToken = regexp.MustCompile(`https://app\.example/auth/verify\?token=([A-Za-z0-9_-]{43})\s`)

// link asks for a sign-in link and returns the token in the email sent, or
// "" if none was.
func (f *fixture) link(t *testing.T, request auth.LinkRequest) string {
	t.Helper()
	before := len(f.outbox.Sent())
	if err := f.service.RequestLink(t.Context(), request, "203.0.113.7"); err != nil {
		t.Fatalf("RequestLink: %v", err)
	}
	sent := f.outbox.Sent()
	if len(sent) == before {
		return ""
	}
	message := sent[len(sent)-1]
	match := linkToken.FindStringSubmatch(message.Text)
	if match == nil {
		t.Fatalf("no link in the email:\n%s", message.Text)
	}
	return match[1]
}

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSignUpAndSignIn(t *testing.T) {
	f := setup(t, auth.Limits{PerEmail: 100, PerIP: 100})
	ctx := t.Context()

	token := f.link(t, auth.LinkRequest{
		Email: " Ana@Example.com ", DisplayName: "  Ana  María ", SourceURL: "https://example.com/post", Create: true,
	})
	if token == "" {
		t.Fatal("no email was sent to someone starting a review")
	}
	sent := f.outbox.Sent()[0]
	if sent.To != "Ana@Example.com" || !strings.Contains(sent.Text, "https://example.com/post") || !strings.Contains(sent.Text, "15 minutes") {
		t.Errorf("email = %+v", sent)
	}

	t.Run("neither the link nor the session is stored as sent", func(t *testing.T) {
		if n := f.count(t, `SELECT count(*) FROM login_tokens WHERE encode(token_hash, 'escape') LIKE '%' || $1 || '%'`, token); n != 0 {
			t.Error("the link's secret is in the database")
		}
		if n := f.count(t, `SELECT count(*) FROM login_tokens WHERE length(token_hash) = 32`); n != 1 {
			t.Errorf("%d hashed links stored, want 1", n)
		}
	})

	t.Run("looking at a link does not use it up", func(t *testing.T) {
		for range 3 {
			email, err := f.service.CheckLink(ctx, token)
			if err != nil || email != "Ana@Example.com" {
				t.Fatalf("CheckLink = %q, %v", email, err)
			}
		}
		if n := f.count(t, `SELECT count(*) FROM sessions`); n != 0 {
			t.Errorf("%d sessions exist before anyone confirmed", n)
		}
	})

	signedIn, err := f.service.SignIn(ctx, token)
	if err != nil {
		t.Fatalf("SignIn: %v", err)
	}
	if signedIn.User.Name != "Ana María" || signedIn.User.Email != "Ana@Example.com" ||
		signedIn.SourceURL != "https://example.com/post" || len(signedIn.SessionToken) != 43 {
		t.Errorf("SignIn = %+v", signedIn)
	}

	t.Run("a link works once", func(t *testing.T) {
		if _, err := f.service.SignIn(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
			t.Errorf("second SignIn: error %v, want ErrInvalidLink", err)
		}
		if _, err := f.service.CheckLink(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
			t.Errorf("CheckLink after use: error %v, want ErrInvalidLink", err)
		}
	})

	t.Run("the session names the person", func(t *testing.T) {
		user, renewed, err := f.service.Session(ctx, signedIn.SessionToken)
		if err != nil || user != signedIn.User || renewed {
			t.Errorf("Session = %+v, renewed %v, %v", user, renewed, err)
		}
		for _, bad := range []string{"", "nonsense", signedIn.SessionToken + "x", token} {
			if _, _, err := f.service.Session(ctx, bad); !errors.Is(err, auth.ErrNoSession) {
				t.Errorf("Session(%q): error %v, want ErrNoSession", bad, err)
			}
		}
	})

	t.Run("a session in use is kept alive, an idle one ends", func(t *testing.T) {
		f.exec(t, `UPDATE sessions SET expires_at = now() + interval '10 days'`)
		if _, renewed, err := f.service.Session(ctx, signedIn.SessionToken); err != nil || !renewed {
			t.Fatalf("Session ten days from expiry: renewed %v, %v", renewed, err)
		}
		if n := f.count(t, `SELECT count(*) FROM sessions WHERE expires_at > now() + interval '29 days'`); n != 1 {
			t.Error("the session was not given its full lifetime again")
		}
		f.exec(t, `UPDATE sessions SET expires_at = now() - interval '1 second'`)
		if _, _, err := f.service.Session(ctx, signedIn.SessionToken); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("expired session: error %v, want ErrNoSession", err)
		}
		f.exec(t, `UPDATE sessions SET expires_at = now() + interval '30 days'`)
	})

	t.Run("someone with an account can ask for a new link, in any letter case", func(t *testing.T) {
		again := f.link(t, auth.LinkRequest{Email: "ana@example.com"})
		if again == "" {
			t.Fatal("no email was sent to someone with an account")
		}
		second, err := f.service.SignIn(ctx, again)
		if err != nil || second.User != signedIn.User || second.SourceURL != "" {
			t.Errorf("SignIn = %+v, %v", second, err)
		}
		// Both browsers stay signed in.
		for _, session := range []string{signedIn.SessionToken, second.SessionToken} {
			if _, _, err := f.service.Session(ctx, session); err != nil {
				t.Errorf("Session: %v", err)
			}
		}
	})

	t.Run("a name typed later does not replace the one chosen", func(t *testing.T) {
		renamed := f.link(t, auth.LinkRequest{Email: "ana@example.com", DisplayName: "Someone Else", Create: true})
		again, err := f.service.SignIn(ctx, renamed)
		if err != nil || again.User.Name != "Ana María" {
			t.Errorf("SignIn = %+v, %v", again, err)
		}
	})

	t.Run("someone without an account gets no email, and no error either", func(t *testing.T) {
		if token := f.link(t, auth.LinkRequest{Email: "nobody@example.com"}); token != "" {
			t.Error("a link was sent to an address with no account")
		}
		if n := f.count(t, `SELECT count(*) FROM users WHERE email = 'nobody@example.com'`); n != 0 {
			t.Error("asking to sign in created an account")
		}
	})

	t.Run("signing out ends that session only", func(t *testing.T) {
		other, err := f.service.SignIn(ctx, f.link(t, auth.LinkRequest{Email: "ana@example.com"}))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.SignOut(ctx, signedIn.SessionToken); err != nil {
			t.Fatalf("SignOut: %v", err)
		}
		if _, _, err := f.service.Session(ctx, signedIn.SessionToken); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("after signing out: error %v, want ErrNoSession", err)
		}
		if _, _, err := f.service.Session(ctx, other.SessionToken); err != nil {
			t.Errorf("the other browser was signed out too: %v", err)
		}
		if err := f.service.SignOut(ctx, signedIn.SessionToken); err != nil {
			t.Errorf("signing out twice: %v", err)
		}
	})
}

func TestLinksThatDoNotWork(t *testing.T) {
	f := setup(t, auth.Limits{PerEmail: 100, PerIP: 100})
	ctx := t.Context()
	request := auth.LinkRequest{Email: "ana@example.com", DisplayName: "Ana", Create: true}

	t.Run("made up", func(t *testing.T) {
		for _, token := range []string{"", "nonsense", strings.Repeat("A", 43)} {
			if _, err := f.service.SignIn(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
				t.Errorf("SignIn(%q): error %v, want ErrInvalidLink", token, err)
			}
			if _, err := f.service.CheckLink(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
				t.Errorf("CheckLink(%q): error %v, want ErrInvalidLink", token, err)
			}
		}
	})

	t.Run("expired", func(t *testing.T) {
		token := f.link(t, request)
		if n := f.count(t, `SELECT count(*) FROM login_tokens
			WHERE expires_at BETWEEN now() + interval '14 minutes' AND now() + interval '15 minutes'`); n != 1 {
			t.Error("a new link should expire in 15 minutes")
		}
		f.exec(t, `UPDATE login_tokens SET expires_at = now() - interval '1 second'`)
		if _, err := f.service.CheckLink(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
			t.Errorf("CheckLink: error %v, want ErrInvalidLink", err)
		}
		if _, err := f.service.SignIn(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
			t.Errorf("SignIn: error %v, want ErrInvalidLink", err)
		}
	})

	t.Run("used by two requests at once: one wins", func(t *testing.T) {
		token := f.link(t, request)
		const tries = 8
		failures := make([]error, tries)
		var wg sync.WaitGroup
		for i := range tries {
			wg.Go(func() { _, failures[i] = f.service.SignIn(context.Background(), token) })
		}
		wg.Wait()
		won := 0
		for _, err := range failures {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, auth.ErrInvalidLink):
				t.Errorf("unexpected error: %v", err)
			}
		}
		if won != 1 {
			t.Errorf("%d requests signed in with one link, want 1", won)
		}
	})

	t.Run("for a disabled account", func(t *testing.T) {
		token := f.link(t, request)
		session, err := f.service.SignIn(ctx, f.link(t, request))
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE users SET disabled_at = now() WHERE email = 'ana@example.com'`)
		if _, err := f.service.CheckLink(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
			t.Errorf("CheckLink: error %v, want ErrInvalidLink", err)
		}
		if _, err := f.service.SignIn(ctx, token); !errors.Is(err, auth.ErrInvalidLink) {
			t.Errorf("SignIn: error %v, want ErrInvalidLink", err)
		}
		if _, _, err := f.service.Session(ctx, session.SessionToken); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("Session: error %v, want ErrNoSession", err)
		}
		if token := f.link(t, request); token != "" {
			t.Error("a link was sent to a disabled account")
		}
	})
}

func TestWhatPeopleTypeIsChecked(t *testing.T) {
	f := setup(t, auth.Limits{PerEmail: 100, PerIP: 100})
	for name, c := range map[string]struct {
		request auth.LinkRequest
		field   string
	}{
		"no address":         {auth.LinkRequest{Email: "", DisplayName: "Ana", Create: true}, "email"},
		"not an address":     {auth.LinkRequest{Email: "ana"}, "email"},
		"two addresses":      {auth.LinkRequest{Email: "ana@example.com, eve@example.com"}, "email"},
		"no name, new":       {auth.LinkRequest{Email: "ana@example.com", Create: true}, "name"},
		"name of only space": {auth.LinkRequest{Email: "ana@example.com", DisplayName: "  ", Create: true}, "name"},
	} {
		err := f.service.RequestLink(t.Context(), c.request, "203.0.113.7")
		var input *auth.InputError
		if !errors.As(err, &input) || input.Field != c.field {
			t.Errorf("%s: error %v, want an InputError for %s", name, err, c.field)
		}
	}
	if len(f.queue.requests) != 0 || f.count(t, `SELECT count(*) FROM rate_limits`) != 0 {
		t.Error("a request that was turned away was sent on or counted")
	}
}

func TestRateLimits(t *testing.T) {
	f := setup(t, auth.Limits{PerEmail: 3, PerIP: 5})
	ctx := t.Context()
	ask := func(email, ip string) error {
		return f.service.RequestLink(ctx, auth.LinkRequest{Email: email}, ip)
	}

	t.Run("per address, whatever its letter case and whether or not it has an account", func(t *testing.T) {
		for i := range 3 {
			if err := ask("ana@example.com", "198.51.100."+string(rune('1'+i))); err != nil {
				t.Fatalf("request %d: %v", i+1, err)
			}
		}
		if err := ask("ANA@example.com", "198.51.100.9"); !errors.Is(err, auth.ErrRateLimited) {
			t.Errorf("fourth request: error %v, want ErrRateLimited", err)
		}
		if err := ask("ben@example.com", "198.51.100.9"); err != nil {
			t.Errorf("another address from the same place: %v", err)
		}
	})

	t.Run("per place asked from", func(t *testing.T) {
		for i := range 5 {
			if err := ask("user"+string(rune('a'+i))+"@example.com", "203.0.113.7"); err != nil {
				t.Fatalf("request %d: %v", i+1, err)
			}
		}
		if err := ask("userz@example.com", "203.0.113.7"); !errors.Is(err, auth.ErrRateLimited) {
			t.Errorf("sixth request: error %v, want ErrRateLimited", err)
		}
		if err := ask("userz@example.com", "203.0.113.8"); err != nil {
			t.Errorf("the same address from elsewhere: %v", err)
		}
	})

	t.Run("an IPv6 network counts as one place", func(t *testing.T) {
		for i := range 5 {
			if err := ask("v6"+string(rune('a'+i))+"@example.com", "2001:db8:1:2::"+string(rune('1'+i))); err != nil {
				t.Fatalf("request %d: %v", i+1, err)
			}
		}
		if err := ask("v6z@example.com", "2001:db8:1:2:ffff::1"); !errors.Is(err, auth.ErrRateLimited) {
			t.Errorf("sixth request from the /64: error %v, want ErrRateLimited", err)
		}
	})

	t.Run("a limited request is not sent on", func(t *testing.T) {
		before := len(f.queue.requests)
		if err := ask("ana@example.com", "192.0.2.1"); !errors.Is(err, auth.ErrRateLimited) {
			t.Fatalf("error %v, want ErrRateLimited", err)
		}
		if len(f.queue.requests) != before {
			t.Error("the request was queued all the same")
		}
	})

	t.Run("the next hour starts from nothing", func(t *testing.T) {
		f.exec(t, `UPDATE rate_limits SET window_start = window_start - interval '1 hour'`)
		if err := ask("ana@example.com", "203.0.113.7"); err != nil {
			t.Errorf("request in a new hour: %v", err)
		}
	})
}

func TestCleanup(t *testing.T) {
	f := setup(t, auth.Limits{PerEmail: 100, PerIP: 100})
	ctx := t.Context()
	request := auth.LinkRequest{Email: "ana@example.com", DisplayName: "Ana", Create: true}

	old, err := f.service.SignIn(ctx, f.link(t, request))
	if err != nil {
		t.Fatal(err)
	}
	f.link(t, request) // an old link nobody used
	f.exec(t, `UPDATE login_tokens SET expires_at = now() - interval '2 days'`)
	f.exec(t, `UPDATE sessions SET expires_at = now() - interval '1 minute'`)
	f.exec(t, `UPDATE rate_limits SET window_start = window_start - interval '2 days'`)

	current, err := f.service.SignIn(ctx, f.link(t, request))
	if err != nil {
		t.Fatal(err)
	}
	fresh := f.link(t, request)

	if err := f.service.Cleanup(ctx); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	for table, want := range map[string]int{"login_tokens": 2, "sessions": 1, "rate_limits": 2} {
		if got := f.count(t, `SELECT count(*) FROM `+table); got != want {
			t.Errorf("%s has %d rows after cleanup, want %d", table, got, want)
		}
	}
	if _, _, err := f.service.Session(ctx, old.SessionToken); !errors.Is(err, auth.ErrNoSession) {
		t.Errorf("the expired session: error %v", err)
	}
	if _, _, err := f.service.Session(ctx, current.SessionToken); err != nil {
		t.Errorf("the current session went too: %v", err)
	}
	if _, err := f.service.CheckLink(ctx, fresh); err != nil {
		t.Errorf("the fresh link went too: %v", err)
	}
}

func TestMailFailureIsReported(t *testing.T) {
	f := setup(t, auth.Limits{PerEmail: 100, PerIP: 100})
	f.outbox.Err = errors.New("mail service is down")
	err := f.service.SendLink(t.Context(), auth.LinkRequest{Email: "ana@example.com", DisplayName: "Ana", Create: true})
	if err == nil || !strings.Contains(err.Error(), "mail service is down") {
		t.Errorf("SendLink = %v, want the mail failure, so that the job is tried again", err)
	}
}
