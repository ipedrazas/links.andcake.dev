package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"

	"github.com/google/uuid"

	"github.com/ipedrazas/links.andcake.dev/internal/auth"
	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
)

// maxThreadRequest bounds the body of a request that creates a thread: the
// longest selection and comment allowed, with room for JSON escaping.
const maxThreadRequest = 256 << 10

// maxCommentRequest bounds the body of a request that carries one comment.
const maxCommentRequest = 128 << 10

const notFoundMessage = "That could not be found. It may have been deleted."

func (a *App) listThreads(w http.ResponseWriter, r *http.Request, user auth.User) {
	reviewID, ok := a.pathID(w, r)
	if !ok {
		return
	}
	threads, err := a.Reviews.ListThreads(r.Context(), reviewID, user.ID)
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

func (a *App) createThread(w http.ResponseWriter, r *http.Request, user auth.User) {
	reviewID, ok := a.pathID(w, r)
	if !ok {
		return
	}
	var request createThreadRequest
	if !a.decode(w, r, maxThreadRequest, &request) {
		return
	}
	thread, err := a.Reviews.CreateThread(r.Context(), reviewID, user.ID, reviews.NewThread{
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

type commentRequest struct {
	Body string `json:"body"`
}

func (a *App) replyToThread(w http.ResponseWriter, r *http.Request, user auth.User) {
	threadID, ok := a.pathID(w, r)
	if !ok {
		return
	}
	var request commentRequest
	if !a.decode(w, r, maxCommentRequest, &request) {
		return
	}
	thread, err := a.Reviews.Reply(r.Context(), threadID, user.ID, request.Body)
	if err != nil {
		a.apiError(w, err)
		return
	}
	a.json(w, http.StatusCreated, thread)
}

func (a *App) editComment(w http.ResponseWriter, r *http.Request, user auth.User) {
	commentID, ok := a.pathID(w, r)
	if !ok {
		return
	}
	var request commentRequest
	if !a.decode(w, r, maxCommentRequest, &request) {
		return
	}
	thread, err := a.Reviews.EditComment(r.Context(), commentID, user.ID, request.Body)
	if err != nil {
		a.apiError(w, err)
		return
	}
	a.json(w, http.StatusOK, thread)
}

// settleThread returns the handler for resolving or reopening a thread.
// These requests have no body, so unlike the others they do not have the
// JSON content type as a barrier; the cross-origin check covers them.
func (a *App) settleThread(settle func(ctx context.Context, threadID, userID uuid.UUID) (*reviews.Thread, error)) userHandler {
	return func(w http.ResponseWriter, r *http.Request, user auth.User) {
		threadID, ok := a.pathID(w, r)
		if !ok {
			return
		}
		thread, err := settle(r.Context(), threadID, user.ID)
		if err != nil {
			a.apiError(w, err)
			return
		}
		a.json(w, http.StatusOK, thread)
	}
}

// deleteComment answers with the comment's thread as it now stands, or with
// no content if the thread went with its last comment.
func (a *App) deleteComment(w http.ResponseWriter, r *http.Request, user auth.User) {
	commentID, ok := a.pathID(w, r)
	if !ok {
		return
	}
	thread, err := a.Reviews.DeleteComment(r.Context(), commentID, user.ID)
	if err != nil {
		a.apiError(w, err)
		return
	}
	if thread == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	a.json(w, http.StatusOK, thread)
}

// pathID reads the id in the path, answering 404 itself if it is not one.
func (a *App) pathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		a.jsonError(w, http.StatusNotFound, notFoundMessage)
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
	var forbidden *reviews.ForbiddenError
	switch {
	case errors.As(err, &invalid):
		a.jsonError(w, http.StatusUnprocessableEntity, invalid.Reason)
	case errors.Is(err, reviews.ErrNotFound):
		a.jsonError(w, http.StatusNotFound, notFoundMessage)
	case errors.As(err, &forbidden):
		a.jsonError(w, http.StatusForbidden, forbidden.Reason)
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
