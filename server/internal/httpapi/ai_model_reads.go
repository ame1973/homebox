package httpapi

import (
	"errors"
	"net/http"

	"homebox/internal/store"
)

const aiModelListPath = "/api/v1/ai/models"

// Registry claims are private live metadata, not a verified model manifest.
func (a *authAPI) serveAIModelReads(w http.ResponseWriter, r *http.Request, requestID string) bool {
	if r.URL.Path != aiModelListPath {
		return false
	}
	if !a.requireAdmin(w, r, requestID) {
		return true
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "The method is not supported for this route.", requestID)
		return true
	}
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use the exact model registry path without query parameters.", requestID)
		return true
	}
	if !requireNoBody(w, r, requestID) {
		return true
	}
	token, _ := sessionToken(r)
	models, err := a.auth.ReadAIModelSources(r.Context(), token)
	switch {
	case err == nil:
		writeJSON(w, struct {
			Data []store.AIModelSource `json:"data"`
		}{Data: models})
	case errors.Is(err, store.ErrAuthentication), errors.Is(err, store.ErrPasswordChangeRequired):
		writeAuthError(w, err, requestID)
	default:
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Model registry is temporarily unavailable. Review the source and retry explicitly later.", requestID)
	}
	return true
}
