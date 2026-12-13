package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

func get(t *testing.T, db Pinger, path string) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := New(db, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	return rec
}

func TestHealthz(t *testing.T) {
	tests := []struct {
		name     string
		db       fakeDB
		wantCode int
		wantBody string
	}{
		{"database reachable", fakeDB{}, http.StatusOK, `{"status":"ok","database":"ok"}`},
		{"database down", fakeDB{err: errors.New("down")}, http.StatusServiceUnavailable, `{"status":"unavailable","database":"unreachable"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(t, tt.db, "/healthz")
			if rec.Code != tt.wantCode {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantCode)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tt.wantBody {
				t.Errorf("body = %s, want %s", got, tt.wantBody)
			}
		})
	}
}

func TestIndexLoadsTheBundle(t *testing.T) {
	rec := get(t, fakeDB{}, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `src="/static/dist/review.js"`) {
		t.Error("index page does not load the review bundle")
	}
}

func TestUnknownPathIsNotFound(t *testing.T) {
	if rec := get(t, fakeDB{}, "/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}
