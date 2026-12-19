package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	unreadOnly := query.Get("unread") == "1" || strings.EqualFold(query.Get("unread"), "true")
	limit, _ := strconv.Atoi(query.Get("limit"))
	offset, _ := strconv.Atoi(query.Get("offset"))
	items, unreadCount, err := s.notifications.List(r.Context(), state.Actor.ID, unreadOnly, limit, offset)
	if err != nil {
		s.writeInternalError(w, "list notifications", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"notifications": items,
		"unreadCount":   unreadCount,
	})
}

func (s *Server) handleUnreadNotificationCount(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	count, err := s.notifications.UnreadCount(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "count notifications", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unreadCount": count})
}

func (s *Server) handleMarkNotificationRead(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if err := s.notifications.MarkRead(r.Context(), state.Actor.ID, r.PathValue("id")); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "notification not found")
			return
		}
		s.writeInternalError(w, "mark notification read", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMarkAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	updated, err := s.notifications.MarkAllRead(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "mark all notifications read", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

func (s *Server) handleDeleteNotification(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if err := s.notifications.Delete(r.Context(), state.Actor.ID, r.PathValue("id")); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "notification not found")
			return
		}
		s.writeInternalError(w, "delete notification", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
