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
}

// App holds what the app origin's handlers need.
type App struct {
	DB             Pinger
	Reviews        ReviewService
	Tokens         *snaptoken.Signer
	SnapshotOrigin string
	// OwnerID owns every review until sign-in exists.
	OwnerID uuid.UUID
	Logger  *slog.Logger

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
	mux.HandleFunc("GET /api/reviews/{id}/snapshot", a.snapshotStatus)
	return a.securityHeaders(mux), nil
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

	review, err := a.Reviews.Create(r.Context(), a.OwnerID, rawURL)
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
	ID         string
	Title      string
	SourceURL  string
	Status     string
	Error      string
	CapturedAt time.Time
	// FrameURL is set once the snapshot is ready to show.
	FrameURL string
}

func (a *App) showReview(w http.ResponseWriter, r *http.Request) {
	review, ok := a.review(w, r)
	if !ok {
		return
	}
	page := reviewPage{
		ID:        review.ID.String(),
		Title:     review.Title,
		SourceURL: review.SourceUrl,
		Status:    review.Snapshot.Status,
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
