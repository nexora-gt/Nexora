package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleCreateOrg(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Slug        string `json:"slug"`
		DisplayName string `json:"displayName"`
		Bio         string `json:"bio"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	org, err := s.actors.CreateOrganization(r.Context(), s.cfg.ExternalOrigin(), *state.Actor, input.Slug, input.DisplayName, input.Bio)
	if err != nil {
		s.mapError(w, "create organization", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"actor": actorDTO(org), "role": "owner"})
}

func (s *Server) loadOrg(w http.ResponseWriter, r *http.Request) (identity.Actor, bool) {
	slug := strings.ToLower(strings.TrimSpace(r.PathValue("slug")))
	org, err := s.actors.GetOrganizationBySlug(r.Context(), s.db.Pool, s.cfg.Domain(), slug)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "organization not found")
			return identity.Actor{}, false
		}
		s.writeInternalError(w, "load organization", err)
		return identity.Actor{}, false
	}
	return org, true
}

func (s *Server) handleGetOrg(w http.ResponseWriter, r *http.Request) {
	org, ok := s.loadOrg(w, r)
	if !ok {
		return
	}
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	repos, err := s.repos.ListOwnedByUsernameForViewer(r.Context(), org.Username, state.Actor)
	if err != nil {
		s.writeInternalError(w, "list organization repositories", err)
		return
	}
	resp := map[string]any{
		"actor":        actorDTO(org),
		"repositories": repos,
	}
	if state.Actor != nil {
		role, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, state.Actor.ID)
		if err != nil {
			s.writeInternalError(w, "get organization role", err)
			return
		}
		resp["viewerRole"] = role
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListMyOrgs(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	orgs, err := s.actors.ListOrganizationsForActor(r.Context(), s.db.Pool, s.cfg.Domain(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "list organizations", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"organizations": orgs})
}

func (s *Server) handleListOrgMembers(w http.ResponseWriter, r *http.Request) {
	org, ok := s.loadOrg(w, r)
	if !ok {
		return
	}
	members, err := s.actors.ListOrganizationMembers(r.Context(), s.db.Pool, org.ID)
	if err != nil {
		s.writeInternalError(w, "list organization members", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

func (s *Server) handleAddOrgMember(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	org, ok := s.loadOrg(w, r)
	if !ok {
		return
	}
	callerRole, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "get organization role", err)
		return
	}
	if callerRole != "owner" && callerRole != "admin" {
		writeError(w, http.StatusForbidden, "forbidden", "organization owner or admin permission required")
		return
	}
	var input struct {
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	target, err := s.actors.GetActorByUsername(r.Context(), s.db.Pool, s.cfg.Domain(), strings.ToLower(strings.TrimSpace(input.Username)))
	if err != nil {
		s.mapError(w, "resolve organization member", err)
		return
	}
	if !target.IsLocal() {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "organization members must be local users")
		return
	}
	existingRole, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, target.ID)
	if err != nil {
		s.writeInternalError(w, "get member role", err)
		return
	}
	if (input.Role == "owner" || existingRole == "owner") && callerRole != "owner" {
		writeError(w, http.StatusForbidden, "forbidden", "only an organization owner can manage owners")
		return
	}
	if err := s.actors.UpsertOrganizationMember(r.Context(), org.ID, target, input.Role, *state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "set organization member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveOrgMember(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	org, ok := s.loadOrg(w, r)
	if !ok {
		return
	}
	callerRole, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "get organization role", err)
		return
	}
	if callerRole != "owner" && callerRole != "admin" {
		writeError(w, http.StatusForbidden, "forbidden", "organization owner or admin permission required")
		return
	}
	target, err := s.actors.GetActorByUsername(r.Context(), s.db.Pool, s.cfg.Domain(), strings.ToLower(strings.TrimSpace(r.PathValue("username"))))
	if err != nil {
		s.mapError(w, "resolve organization member", err)
		return
	}
	existingRole, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, target.ID)
	if err != nil {
		s.writeInternalError(w, "get member role", err)
		return
	}
	if existingRole == "" {
		writeError(w, http.StatusNotFound, "not_found", "organization member not found")
		return
	}
	if existingRole == "owner" && callerRole != "owner" {
		writeError(w, http.StatusForbidden, "forbidden", "only an organization owner can remove owners")
		return
	}
	if err := s.actors.RemoveOrganizationMember(r.Context(), org.ID, target, *state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "remove organization member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpdateOrg(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	org, ok := s.loadOrg(w, r)
	if !ok {
		return
	}
	callerRole, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "get organization role", err)
		return
	}
	if callerRole != "owner" && callerRole != "admin" {
		writeError(w, http.StatusForbidden, "forbidden", "organization owner or admin permission required")
		return
	}
	var input struct {
		DisplayName string `json:"displayName"`
		Bio         string `json:"bio"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.actors.UpdateOrganization(r.Context(), org.ID, input.DisplayName, input.Bio, *state.Actor, clientIP(r))
	if err != nil {
		s.mapError(w, "update organization", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actor": actorDTO(updated)})
}

func (s *Server) handleDeleteOrg(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	org, ok := s.loadOrg(w, r)
	if !ok {
		return
	}
	callerRole, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "get organization role", err)
		return
	}
	if callerRole != "owner" {
		writeError(w, http.StatusForbidden, "forbidden", "organization owner permission required")
		return
	}
	if err := s.actors.DeleteOrganization(r.Context(), org.ID, *state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "delete organization", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
