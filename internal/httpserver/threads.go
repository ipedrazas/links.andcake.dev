package httpserver

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"

	"github.com/google/uuid"

	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
)

// maxThreadRequest bounds the body of a request that creates a thread: the
// longest selection and comment allowed, with room for JSON escaping.
const maxThreadRequest = 256 << 10

func (a *App) listThreads(w http.ResponseWriter, r *http.Request) {
	reviewID, ok := a.reviewID(w, r)
	if !ok {
		return
	}
	threads, err := a.Reviews.ListThreads(r.Context(), reviewID)
	if err != nil {
		a.apiError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.json(w, http.StatusOK, threads)
}

type createThreadRequest struct {
	SnapshotID uuid.UUID      `json:"snapshot_id"`
	Target     reviews.Target `json:"target"`
	Body       string         `json:"body"`
}

func (a *App) createThread(w http.ResponseWriter, r *http.Request) {
	reviewID, ok := a.reviewID(w, r)
	if !ok {
		return
	}
	var request createThreadRequest
	if !a.decode(w, r, maxThreadRequest, &request) {
		return
	}
	thread, err := a.Reviews.CreateThread(r.Context(), reviewID, a.OwnerID, reviews.NewThread{
		SnapshotID: request.SnapshotID,
		Target:     request.Target,
		Body:       request.Body,
	})
	if err != nil {
		a.apiError(w, err)
		return
	}
	a.json(w, http.StatusCreated, thread)
}

// reviewID reads the review id from the path, answering 404 itself if it is
// not an id.
func (a *App) reviewID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		a.jsonError(w, http.StatusNotFound, "There is no such review.")
		return uuid.Nil, false
	}
	return id, true
}

// decode reads a JSON request body into dst, answering the request itself
// if the body is not acceptable.
func (a *App) decode(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	// Browsers only send this content type across sites after asking
	// permission, which makes it a second barrier against forged requests.
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		a.jsonError(w, http.StatusUnsupportedMediaType, "Send the request as application/json.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			a.jsonError(w, http.StatusRequestEntityTooLarge, "The request is too large.")
			return false
		}
		a.jsonError(w, http.StatusBadRequest, "The request could not be read: "+err.Error())
		return false
	}
	return true
}

// apiError answers an API request that failed.
func (a *App) apiError(w http.ResponseWriter, err error) {
	var invalid *reviews.InvalidInputError
	switch {
	case errors.As(err, &invalid):
		a.jsonError(w, http.StatusUnprocessableEntity, invalid.Reason)
	case errors.Is(err, reviews.ErrNotFound):
		a.jsonError(w, http.StatusNotFound, "There is no such review.")
	case errors.Is(err, reviews.ErrConflict):
		a.jsonError(w, http.StatusConflict, "The review has changed since this page was loaded. Reload the page and try again.")
	default:
		a.Logger.Error("api request failed", "error", err)
		a.jsonError(w, http.StatusInternalServerError, "Something went wrong. Please try again.")
	}
}

func (a *App) jsonError(w http.ResponseWriter, code int, message string) {
	a.json(w, code, map[string]string{"error": message})
}
