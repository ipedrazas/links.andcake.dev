package httpserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
	"github.com/ipedrazas/links.andcake.dev/internal/snaptoken"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
	"github.com/ipedrazas/links.andcake.dev/internal/web"
)

// SnapshotQueries is the database access the snapshot origin needs.
type SnapshotQueries interface {
	GetSnapshot(ctx context.Context, id uuid.UUID) (dbgen.Snapshot, error)
	GetSnapshotAsset(ctx context.Context, arg dbgen.GetSnapshotAssetParams) (dbgen.Asset, error)
}

// Snapshots serves frozen pages on their own origin. Everything here is
// content captured from other people's sites and is treated as hostile: it
// is never served from the app's origin, and every response carries a
// policy that stops it running code or loading anything from elsewhere.
type Snapshots struct {
	Queries        SnapshotQueries
	Store          reviews.ObjectStore
	Tokens         *snaptoken.Signer
	AppOrigin      string
	SnapshotOrigin string
	Logger         *slog.Logger
}

// Handler returns the snapshot origin's HTTP handler.
func (s *Snapshots) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent.js", s.agent)
	mux.HandleFunc("GET /{token}/{$}", s.document)
	mux.HandleFunc("GET /{token}/a/{name}", s.asset)
	return s.headers(mux)
}

// headers sets the policy for every response from this origin.
//
// The frame that shows a snapshot is sandboxed without allow-same-origin, so
// the document has an opaque origin and 'self' would not match; the origin
// is spelled out instead.
func (s *Snapshots) headers(next http.Handler) http.Handler {
	self := s.SnapshotOrigin
	csp := "default-src 'none'" +
		"; script-src " + self + "/agent.js" + // our script only; inline and captured scripts never run
		"; style-src " + self + " 'unsafe-inline'" + // captured pages rely on inline styles
		"; img-src " + self + " data:" +
		"; font-src " + self + " data:" +
		"; base-uri 'none'; form-action 'none'" +
		"; frame-ancestors " + s.AppOrigin // only the app may show a snapshot
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		// Links in a snapshot open the original site. Do not tell that site
		// the snapshot's address, which contains the access token.
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex")
		// The sandboxed document's origin is opaque, so its font requests
		// are cross-origin. The token in the URL is what controls access.
		h.Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
}

func (s *Snapshots) agent(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(web.Static, "static/dist/agent.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

// authorize returns the ready snapshot that the request's token grants
// access to, answering the request itself if there is none.
func (s *Snapshots) authorize(w http.ResponseWriter, r *http.Request) (dbgen.Snapshot, bool) {
	id, err := s.Tokens.Verify(r.PathValue("token"))
	if err != nil {
		http.Error(w, "This link is not valid or has expired.", http.StatusForbidden)
		return dbgen.Snapshot{}, false
	}
	snapshot, err := s.Queries.GetSnapshot(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (snapshot.Status != "ready" || snapshot.StorageKey == nil)) {
		http.NotFound(w, r)
		return dbgen.Snapshot{}, false
	}
	if err != nil {
		s.fail(w, "get snapshot", err)
		return dbgen.Snapshot{}, false
	}
	return snapshot, true
}

func (s *Snapshots) document(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.authorize(w, r)
	if !ok {
		return
	}
	body, err := s.Store.Get(r.Context(), *snapshot.StorageKey)
	if err != nil {
		s.fail(w, "read snapshot document", err)
		return
	}
	defer body.Close() //nolint:errcheck // read-only
	html, err := io.ReadAll(body)
	if err != nil {
		s.fail(w, "read snapshot document", err)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(s.withAgent(html))
}

// withAgent adds our script to a stored document. It is added when serving,
// not when capturing, so the script can change without touching snapshots.
func (s *Snapshots) withAgent(html []byte) []byte {
	tag := []byte(`<script src="` + s.SnapshotOrigin + `/agent.js"></script>`)
	if i := bytes.LastIndex(html, []byte("</body>")); i >= 0 {
		out := make([]byte, 0, len(html)+len(tag))
		out = append(out, html[:i]...)
		out = append(out, tag...)
		return append(out, html[i:]...)
	}
	return append(html, tag...)
}

var assetName = regexp.MustCompile(`^[0-9a-f]{64}(\.[a-z0-9]{1,5})?$`)

func (s *Snapshots) asset(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.authorize(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if !assetName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	asset, err := s.Queries.GetSnapshotAsset(r.Context(), dbgen.GetSnapshotAssetParams{
		SnapshotID: snapshot.ID,
		Hash:       reviews.AssetHash(name),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "get asset", err)
		return
	}
	body, err := s.Store.Get(r.Context(), asset.StorageKey)
	if err != nil {
		s.fail(w, "read asset", err)
		return
	}
	defer body.Close() //nolint:errcheck // read-only

	w.Header().Set("Content-Type", asset.ContentType)
	// The URL names the content by its hash, so it can be cached for as long
	// as the token in it is valid.
	w.Header().Set("Cache-Control", "private, max-age=900, immutable")
	_, _ = io.Copy(w, body)
}

func (s *Snapshots) fail(w http.ResponseWriter, what string, err error) {
	s.Logger.Error(what, "error", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}
