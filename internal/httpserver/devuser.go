package httpserver

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
)

// devUserCookie names which stand-in user the visitor is acting as. It is
// a choice, not a credential: anyone can set it. Sign-in (phase 8 of the
// plan) replaces all of this.
const devUserCookie = "dev_user"

// user returns who the visitor is acting as.
func (a *App) user(r *http.Request) reviews.Account {
	if cookie, err := r.Cookie(devUserCookie); err == nil {
		for _, user := range a.Users {
			if user.ID.String() == cookie.Value {
				return user
			}
		}
	}
	return a.Users[0]
}

// chooseDevUser switches the visitor to another stand-in user and sends
// them back to the review they were on.
func (a *App) chooseDevUser(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	chosen := r.PostFormValue("user")
	known := false
	for _, user := range a.Users {
		known = known || user.ID.String() == chosen
	}
	if !known {
		http.Error(w, "There is no such user.", http.StatusBadRequest)
		return
	}
	// Not marked Secure: development runs over plain HTTP, and the cookie
	// holds a choice between two stand-ins, not a credential.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // see above
		Name:     devUserCookie,
		Value:    chosen,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	next := "/"
	if reviewID, err := uuid.Parse(r.PostFormValue("review")); err == nil {
		next = "/reviews/" + reviewID.String()
	}
	// A fixed local path plus an id that parsed as a UUID.
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // not an open redirect, see above
}
