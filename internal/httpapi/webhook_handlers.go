package httpapi

import (
	"net/http"
	"strconv"

	"nexora.dev/nexora/internal/webhook"
)

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	webhooks, err := s.webhooks.List(r.Context(), repo.ID)
	if err != nil {
		s.writeInternalError(w, "list webhooks", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": webhooks})
}

func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input webhook.CreateInput
	if err := decodeJSON(w, r, &input, 32<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	created, err := s.webhooks.Create(r.Context(), repo, state.Actor, input, clientIP(r))
	if err != nil {
		s.mapError(w, "create webhook", err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input webhook.UpdateInput
	if err := decodeJSON(w, r, &input, 32<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.webhooks.Update(r.Context(), repo, state.Actor, r.PathValue("id"), input, clientIP(r))
	if err != nil {
		s.mapError(w, "update webhook", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	if err := s.webhooks.Delete(r.Context(), repo, state.Actor, r.PathValue("id"), clientIP(r)); err != nil {
		s.mapError(w, "delete webhook", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	webhookID := r.PathValue("id")
	if _, err := s.webhooks.Get(r.Context(), repo.ID, webhookID); err != nil {
		s.mapError(w, "load webhook", err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	deliveries, err := s.webhooks.ListDeliveries(r.Context(), webhookID, limit)
	if err != nil {
		s.writeInternalError(w, "list webhook deliveries", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": deliveries})
}

func (s *Server) handleRetryWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	webhookID := r.PathValue("id")
	if _, err := s.webhooks.Get(r.Context(), repo.ID, webhookID); err != nil {
		s.mapError(w, "load webhook", err)
		return
	}
	if err := s.webhooks.RetryDelivery(r.Context(), repo, webhookID, r.PathValue("deliveryId"), clientIP(r)); err != nil {
		s.mapError(w, "retry webhook delivery", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePingWebhook(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	delivery, err := s.webhooks.EnqueuePing(r.Context(), repo, r.PathValue("id"))
	if err != nil {
		s.mapError(w, "ping webhook", err)
		return
	}
	writeJSON(w, http.StatusAccepted, delivery)
}
