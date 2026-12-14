// Package httpserver builds the HTTP handlers for the two origins the server
// answers on: the app, and the isolated origin that serves snapshots.
package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
	"github.com/ipedrazas/links.andcake.dev/internal/snaptoken"
	"github.com/ipedrazas/links.andcake.dev/internal/web"
)

// snapshotTokenTTL is how long a snapshot link in a rendered page works. The
// frame loads everything at once, so it only needs to outlive one page load.
const snapshotTokenTTL = 15 * time.Minute

// Pinger reports whether the database is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// ReviewService is what the app needs from the reviews package.
type ReviewService interface {
	Create(ctx context.Context, ownerID uuid.UUID, rawURL string) (*reviews.Review, error)
	Get(ctx context.Context, id uuid.UUID) (*reviews.Review, error)
	Accept(ctx context.Context, reviewID, snapshotID uuid.UUID) error
	Retry(ctx context.Context, reviewID uuid.UUID) error
	ListThreads(ctx context.Context, reviewID uuid.UUID) (*reviews.Threads, error)
	CreateThread(ctx context.Context, reviewID, authorID uuid.UUID, input reviews.NewThread) (*reviews.Thread, error)
	Reply(ctx context.Context, threadID, authorID uuid.UUID, body string) (*reviews.Thread, error)
	EditComment(ctx context.Context, commentID, userID uuid.UUID, body string) (*reviews.Thread, error)
	DeleteComment(ctx context.Context, commentID, userID uuid.UUID) (*reviews.Thread, error)
	Resolve(ctx context.Context, threadID, userID uuid.UUID) (*reviews.Thread, error)
	Reopen(ctx context.Context, threadID, userID uuid.UUID) (*reviews.Thread, error)
}

// App holds what the app origin's handlers need.
type App struct {
	DB             Pinger
	Reviews        ReviewService
	Tokens         *snaptoken.Signer
	SnapshotOrigin string
	// Users are the stand-in users a visitor can act as until sign-in
	// exists. There is at least one; the first is the default.
	Users  []reviews.Account
	Logger *slog.Logger

	templates *template.Template
}

// Handler returns the app origin's HTTP handler.
func (a *App) Handler() (http.Handler, error) {
	templates, err := template.ParseFS(web.Templates, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	a.templates = templates

	static, err := fs.Sub(web.Static, "static")
	if err != nil {
		return nil, fmt.Errorf("open static files: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", a.index)
	mux.HandleFunc("POST /reviews", a.createReview)
	mux.HandleFunc("GET /reviews/{id}", a.showReview)
	mux.HandleFunc("POST /reviews/{id}/accept", a.acceptSnapshot)
	mux.HandleFunc("POST /reviews/{id}/snapshots", a.retryCapture)
	mux.HandleFunc("GET /api/reviews/{id}/snapshot", a.snapshotStatus)
	mux.HandleFunc("GET /api/reviews/{id}/threads", a.listThreads)
	mux.HandleFunc("POST /api/reviews/{id}/threads", a.createThread)
	mux.HandleFunc("POST /api/threads/{id}/comments", a.replyToThread)
	mux.HandleFunc("POST /api/threads/{id}/resolve", a.settleThread(a.Reviews.Resolve))
	mux.HandleFunc("POST /api/threads/{id}/reopen", a.settleThread(a.Reviews.Reopen))
	mux.HandleFunc("PATCH /api/comments/{id}", a.editComment)
	mux.HandleFunc("DELETE /api/comments/{id}", a.deleteComment)
	mux.HandleFunc("POST /dev/user", a.chooseDevUser)

	// Refuse state-changing requests that a browser says came from another
	// site. Requests with no such signal (curl, tests) pass.
	sameSite := http.NewCrossOriginProtection().Handler(mux)
	return a.securityHeaders(sameSite), nil
}

// securityHeaders applies to every app response. The only frame the app may
// show is a snapshot, and nothing may frame the app.
func (a *App) securityHeaders(next http.Handler) http.Handler {
	csp := "default-src 'self'; frame-src " + a.SnapshotOrigin +
		"; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Robots-Tag", "noindex")
		next.ServeHTTP(w, r)
	})
}

func (a *App) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	body, code := map[string]string{"status": "ok", "database": "ok"}, http.StatusOK
	if err := a.DB.Ping(ctx); err != nil {
		a.Logger.Error("health check: database unreachable", "error", err)
		body, code = map[string]string{"status": "unavailable", "database": "unreachable"}, http.StatusServiceUnavailable
	}
	a.json(w, code, body)
}

type indexPage struct {
	URL   string
	Error string
}

func (a *App) index(w http.ResponseWriter, _ *http.Request) {
	a.render(w, http.StatusOK, "index.html", indexPage{})
}

func (a *App) createReview(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	rawURL := r.PostFormValue("url")

	review, err := a.Reviews.Create(r.Context(), a.user(r).ID, rawURL)
	var invalid *reviews.InvalidURLError
	switch {
	case errors.As(err, &invalid):
		a.render(w, http.StatusUnprocessableEntity, "index.html", indexPage{URL: rawURL, Error: invalid.Reason})
	case err != nil:
		a.Logger.Error("create review", "error", err)
		a.render(w, http.StatusInternalServerError, "index.html", indexPage{URL: rawURL, Error: "Something went wrong. Please try again."})
	default:
		// A fixed local path plus an id we generated; nothing from the request.
		http.Redirect(w, r, "/reviews/"+review.ID.String(), http.StatusSeeOther) //nolint:gosec // not an open redirect, see above
	}
}

type reviewPage struct {
	ID string
	// OwnerID is who the review belongs to; they may resolve any thread.
	OwnerID    string
	Title      string
	SourceURL  string
	Status     string
	Error      string
	CapturedAt time.Time
	// FrameURL is set once the snapshot is ready to show.
	FrameURL string
	// SnapshotID names the snapshot on show, so that Accept accepts it and
	// not one that has replaced it since.
	SnapshotID string
	// Live is true once the owner has accepted a snapshot. Until then the
	// snapshot is a preview only the owner sees.
	Live     bool
	CanRetry bool
	// User is who the visitor is acting as, and OtherUsers who else they
	// could be.
	User       reviews.Account
	OtherUsers []reviews.Account
}

func (a *App) showReview(w http.ResponseWriter, r *http.Request) {
	review, ok := a.review(w, r)
	if !ok {
		return
	}
	page := reviewPage{
		ID:         review.ID.String(),
		OwnerID:    review.OwnerID.String(),
		Title:      review.Title,
		SourceURL:  review.SourceUrl,
		Status:     review.Snapshot.Status,
		SnapshotID: review.Snapshot.ID.String(),
		Live:       review.Live(),
		CanRetry:   review.CanRetry(),
		User:       a.user(r),
	}
	for _, user := range a.Users {
		if user.ID != page.User.ID {
			page.OtherUsers = append(page.OtherUsers, user)
		}
	}
	if page.Title == "" {
		page.Title = review.SourceUrl
	}
	if review.Snapshot.Error != nil {
		page.Error = *review.Snapshot.Error
	}
	if review.Snapshot.Status == "ready" {
		if review.Snapshot.CapturedAt != nil {
			page.CapturedAt = *review.Snapshot.CapturedAt
		}
		token := a.Tokens.Issue(review.Snapshot.ID, snapshotTokenTTL)
		page.FrameURL = a.SnapshotOrigin + "/" + token + "/"
	}
	a.render(w, http.StatusOK, "review.html", page)
}

func (a *App) acceptSnapshot(w http.ResponseWriter, r *http.Request) {
	reviewID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	snapshotID, err := uuid.Parse(r.PostFormValue("snapshot"))
	if err != nil {
		http.Error(w, "The form is missing the snapshot to accept.", http.StatusBadRequest)
		return
	}
	a.changed(w, r, reviewID, a.Reviews.Accept(r.Context(), reviewID, snapshotID))
}

func (a *App) retryCapture(w http.ResponseWriter, r *http.Request) {
	reviewID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a.changed(w, r, reviewID, a.Reviews.Retry(r.Context(), reviewID))
}

// changed answers a request that tried to change a review. On success, and
// also when the review had already moved on (a double click, a second tab),
// the answer is the review page, which shows where things stand now.
func (a *App) changed(w http.ResponseWriter, r *http.Request, reviewID uuid.UUID, err error) {
	switch {
	case err == nil, errors.Is(err, reviews.ErrConflict):
		// A fixed local path plus an id that parsed as a UUID.
		http.Redirect(w, r, "/reviews/"+reviewID.String(), http.StatusSeeOther) //nolint:gosec // not an open redirect, see above
	case errors.Is(err, reviews.ErrNotFound):
		http.NotFound(w, r)
	default:
		a.Logger.Error("change review", "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
	}
}

func (a *App) snapshotStatus(w http.ResponseWriter, r *http.Request) {
	review, ok := a.review(w, r)
	if !ok {
		return
	}
	a.json(w, http.StatusOK, map[string]string{"status": review.Snapshot.Status})
}

// review loads the review named in the path, answering 404 itself if there
// is none.
func (a *App) review(w http.ResponseWriter, r *http.Request) (*reviews.Review, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	review, err := a.Reviews.Get(r.Context(), id)
	if errors.Is(err, reviews.ErrNotFound) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		a.Logger.Error("get review", "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return nil, false
	}
	return review, true
}

func (a *App) render(w http.ResponseWriter, code int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := a.templates.ExecuteTemplate(w, name, data); err != nil {
		a.Logger.Error("render template", "template", name, "error", err)
	}
}

func (a *App) json(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		a.Logger.Error("write json response", "error", err)
	}
}
