package httpserver

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/ipedrazas/links.andcake.dev/internal/auth"
)

// linkMinutes is how long a sign-in link works, for telling people.
var linkMinutes = strconv.Itoa(int(auth.LinkLifetime.Minutes()))

// userHandler is a handler for requests from someone who is signed in.
type userHandler func(w http.ResponseWriter, r *http.Request, user auth.User)

// page wraps a handler for a page that needs a signed-in person. Anyone
// else is sent to sign in.
func (a *App) page(next userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := a.session(w, r)
		if !ok {
			http.Redirect(w, r, "/signin", http.StatusSeeOther)
			return
		}
		next(w, r, user)
	}
}

// api wraps a handler for an API request that needs a signed-in person.
func (a *App) api(next userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := a.session(w, r)
		if !ok {
			a.jsonError(w, http.StatusUnauthorized, "You are signed out. Reload the page and sign in again.")
			return
		}
		next(w, r, user)
	}
}

// sessionCookie is the name of the cookie that holds the session token.
// The "__Host-" prefix makes browsers refuse the cookie unless it is
// Secure, has no Domain and covers the whole host, so nothing on a sibling
// subdomain can plant one. Browsers do not accept that prefix over plain
// HTTP, so local development goes without it.
func (a *App) sessionCookie() string {
	if a.SecureCookies {
		return "__Host-session"
	}
	return "session"
}

func (a *App) setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	// Secure whenever the app is served over HTTPS; local development is
	// plain HTTP, where a Secure cookie would never come back.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name:     a.sessionCookie(),
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (a *App) sessionToken(r *http.Request) string {
	cookie, err := r.Cookie(a.sessionCookie())
	if err != nil {
		return ""
	}
	return cookie.Value
}

// session returns the person the request comes from, if they are signed
// in. It keeps the cookie alive as long as the session it names.
func (a *App) session(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	token := a.sessionToken(r)
	if token == "" {
		return auth.User{}, false
	}
	user, renewed, err := a.Auth.Session(r.Context(), token)
	if err != nil {
		if !errors.Is(err, auth.ErrNoSession) {
			a.Logger.Error("read session", "error", err)
		}
		return auth.User{}, false
	}
	if renewed {
		a.setSessionCookie(w, token, int(auth.SessionLifetime.Seconds()))
	}
	return user, true
}

// clientIP is the address the request came from, for rate limits.
func (a *App) clientIP(r *http.Request) string {
	if a.TrustProxy {
		// Our proxy appends the address it saw to whatever the client
		// sent, so only the last entry can be believed.
		forwarded := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if last := strings.TrimSpace(forwarded[len(forwarded)-1]); last != "" {
			return last
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type messagePage struct {
	Title, Text string
}

// message shows a page that only says something.
func (a *App) message(w http.ResponseWriter, code int, page messagePage) {
	w.Header().Set("Cache-Control", "no-store")
	a.render(w, code, "message.html", page)
}

func (a *App) tooManyLinks(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "3600")
	a.message(w, http.StatusTooManyRequests, messagePage{
		Title: "Too many sign-in links",
		Text:  "Too many links have been asked for from here or for that address. Use the most recent one we sent, or try again in an hour.",
	})
}

type signInPage struct {
	Email, Error string
}

func (a *App) signInPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.session(w, r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.render(w, http.StatusOK, "signin.html", signInPage{})
}

// requestLink sends a sign-in link to someone who has an account. The
// answer is the same if they do not, so that this page cannot be used to
// find out who uses the app.
func (a *App) requestLink(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	email := strings.TrimSpace(r.PostFormValue("email"))

	err := a.Auth.RequestLink(r.Context(), auth.LinkRequest{Email: email}, a.clientIP(r))
	var invalid *auth.InputError
	switch {
	case errors.As(err, &invalid):
		a.render(w, http.StatusUnprocessableEntity, "signin.html", signInPage{Email: email, Error: invalid.Reason})
	case errors.Is(err, auth.ErrRateLimited):
		a.tooManyLinks(w)
	case err != nil:
		a.Logger.Error("request sign-in link", "error", err)
		a.render(w, http.StatusInternalServerError, "signin.html", signInPage{Email: email, Error: "Something went wrong. Please try again."})
	default:
		a.message(w, http.StatusOK, messagePage{
			Title: "Check your email",
			Text: "If " + email + " has an account here, we sent it a sign-in link. It works for " + linkMinutes +
				" minutes. If nothing arrives, check the address, or start a review to create an account.",
		})
	}
}

type verifyPage struct {
	// Token and Email are set for a link that can be used.
	Token, Email string
}

// verifyPage is where a sign-in link leads. It only shows a button: mail
// scanners and link previews open links, and must not use them up.
func (a *App) verifyPage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	w.Header().Set("Cache-Control", "no-store")

	email, err := a.Auth.CheckLink(r.Context(), token)
	switch {
	case errors.Is(err, auth.ErrInvalidLink):
		a.render(w, http.StatusGone, "verify.html", verifyPage{})
	case err != nil:
		a.Logger.Error("check sign-in link", "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
	default:
		a.render(w, http.StatusOK, "verify.html", verifyPage{Token: token, Email: email})
	}
}

// verify uses the link up and signs the person in. If they asked for the
// link by submitting a page, their review of it starts now.
func (a *App) verify(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")

	signedIn, err := a.Auth.SignIn(r.Context(), r.PostFormValue("token"))
	if errors.Is(err, auth.ErrInvalidLink) {
		a.render(w, http.StatusGone, "verify.html", verifyPage{})
		return
	}
	if err != nil {
		a.Logger.Error("sign in", "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	// Whoever was signed in here before is not any more.
	if previous := a.sessionToken(r); previous != "" {
		if err := a.Auth.SignOut(r.Context(), previous); err != nil {
			a.Logger.Error("end previous session", "error", err)
		}
	}
	a.setSessionCookie(w, signedIn.SessionToken, int(auth.SessionLifetime.Seconds()))

	next := "/"
	if signedIn.SourceURL != "" {
		review, err := a.Reviews.Create(r.Context(), signedIn.User.ID, signedIn.SourceURL)
		if err != nil {
			// They are signed in all the same, and can submit the page again.
			a.Logger.Error("start review after sign-in", "error", err)
		} else {
			next = "/reviews/" + review.ID.String()
		}
	}
	// A fixed local path, or one plus an id we generated.
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // not an open redirect, see above
}

func (a *App) signOut(w http.ResponseWriter, r *http.Request) {
	if err := a.Auth.SignOut(r.Context(), a.sessionToken(r)); err != nil {
		a.Logger.Error("sign out", "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	a.setSessionCookie(w, "", -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
