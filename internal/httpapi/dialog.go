package httpapi

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"social-network/internal/dialog"
)

type dialogSendRequest struct {
	Text string `json:"text"`
}

// DialogSend handles POST /dialog/{user_id}/send: the authenticated user sends
// a message to the user in the path.
//
// The handler deliberately knows nothing about shards: the dialog service maps
// the pair of participants to one virtual shard and one physical node.
func (h *Handler) DialogSend(w http.ResponseWriter, r *http.Request) {
	ctx := h.store.WithReadOnly(r.Context())
	userID, ok := h.authenticate(ctx, r, w)
	if !ok {
		return
	}

	peerID, err := idFromRequest(r, &friendRequest{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var req dialogSendRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}

	if h.dialogs == nil {
		writeError(w, http.StatusServiceUnavailable, "dialog storage is not configured")
		return
	}
	if err := h.dialogs.Send(r.Context(), userID, peerID, text); err != nil {
		if errors.Is(err, dialog.ErrBadText) {
			writeError(w, http.StatusBadRequest, "text must be between 1 and 4096 characters")
			return
		}
		if errors.Is(err, dialog.ErrShardNotFound) {
			log.Printf("dialog send %d -> %d: %v", userID, peerID, err)
			writeError(w, http.StatusServiceUnavailable, "dialog shard is unavailable")
			return
		}
		log.Printf("dialog send %d -> %d: %v", userID, peerID, err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// DialogList handles GET /dialog/{user_id}/list: the dialog between the
// authenticated user and the user in the path, oldest first.
//
// Optional limit/offset parameters exist for the load tests; without them the
// whole dialog is returned, which matches the course specification.
func (h *Handler) DialogList(w http.ResponseWriter, r *http.Request) {
	ctx := h.store.WithReadOnly(r.Context())
	userID, ok := h.authenticate(ctx, r, w)
	if !ok {
		return
	}

	peerID, err := idFromRequest(r, &friendRequest{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	q := r.URL.Query()
	offset, err := intParam(q.Get("offset"), 0)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, "offset must be a non-negative number")
		return
	}
	limit, err := intParam(q.Get("limit"), 0)
	if err != nil || limit < 0 {
		writeError(w, http.StatusBadRequest, "limit must be a non-negative number")
		return
	}

	if h.dialogs == nil {
		writeError(w, http.StatusServiceUnavailable, "dialog storage is not configured")
		return
	}
	msgs, err := h.dialogs.List(r.Context(), userID, peerID, limit, offset)
	if err != nil {
		log.Printf("dialog list %d <-> %d: %v", userID, peerID, err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, msgs)
}

// DialogShards handles GET /admin/dialog/shards: the shard map, per-node
// message counts and the virtual shards currently being moved.
func (h *Handler) DialogShards(w http.ResponseWriter, r *http.Request) {
	ctx := h.store.WithReadOnly(r.Context())
	if _, ok := h.authenticate(ctx, r, w); !ok {
		return
	}
	if h.dialogs == nil {
		writeError(w, http.StatusServiceUnavailable, "dialog storage is not configured")
		return
	}
	status, err := h.dialogs.Status(r.Context())
	if err != nil {
		log.Printf("dialog status: %v", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": status,
		"stats":  h.dialogs.Stats(),
	})
}
