package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"

	"social-network/internal/store"
)

// FeedWS upgrades the connection and pushes /post/feed/posted events: the
// posts of the user's friends, delivered in real time.
//
// The token is accepted either in the Authorization header (native clients) or
// as a ?token= query parameter: the browser WebSocket API cannot set headers.
func (h *Handler) FeedWS(w http.ResponseWriter, r *http.Request) {
	token, ok := wsToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "missing token")
		return
	}

	// Authentication reads the session table; do it outside the read-only
	// replica context because the connection outlives the request context.
	userID, err := h.store.UserIDByToken(context.Background(), token)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		log.Printf("ws auth: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	if h.hub == nil {
		writeError(w, http.StatusServiceUnavailable, "realtime is not configured")
		return
	}
	h.hub.Serve(w, r, userID)
}

func wsToken(r *http.Request) (string, bool) {
	if t, ok := bearerToken(r); ok {
		return t, true
	}
	if t := r.URL.Query().Get("token"); t != "" {
		return t, true
	}
	return "", false
}
