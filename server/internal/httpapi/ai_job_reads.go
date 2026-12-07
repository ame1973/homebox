package httpapi

import (
	"errors"
	"net/http"
	"net/url"

	"homebox/internal/store"
)

const aiJobListPath = "/api/v1/ai/jobs"

// Job status is a live private diagnostic, not a worker or a mutation proof.
func (a *authAPI) serveAIJobReads(w http.ResponseWriter, r *http.Request, requestID string) bool {
	// Submission is a separately contracted operation, not implemented here.
	if r.URL.Path != aiJobListPath || r.Method == http.MethodPost {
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
	if r.URL.RawPath != "" {
		writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use the exact AI job list path and documented query parameters.", requestID)
		return true
	}
	if !requireNoBody(w, r, requestID) {
		return true
	}
	cursor, limit, status, ok := aiJobListQuery(w, r, requestID)
	if !ok {
		return true
	}
	token, _ := sessionToken(r)
	page, err := a.auth.PageAIJobStatus(r.Context(), token, cursor, limit, status)
	switch {
	case err == nil:
		writeJSON(w, page)
	case errors.Is(err, store.ErrAuthentication), errors.Is(err, store.ErrPasswordChangeRequired):
		writeAuthError(w, err, requestID)
	case errors.Is(err, store.ErrInvalidCursor):
		writeError(w, http.StatusBadRequest, "INVALID_CURSOR", "Refresh the job status list; its continuation is invalid, expired or differently scoped.", requestID)
	case errors.Is(err, store.ErrDomainInput):
		aiJobQueryError(w, requestID)
	default:
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Job status is temporarily unavailable. Review the source and retry explicitly later.", requestID)
	}
	return true
}

func aiJobQueryError(w http.ResponseWriter, requestID string) {
	writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use one valid job status, bounded limit and opaque cursor.", requestID)
}

func aiJobListQuery(w http.ResponseWriter, r *http.Request, requestID string) (string, int, string, bool) {
	invalid := func() (string, int, string, bool) {
		aiJobQueryError(w, requestID)
		return "", 0, "", false
	}
	if len(r.URL.RawQuery) > 16<<10 {
		return invalid()
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalid()
	}
	status := ""
	if entries, present := values["status"]; present {
		if len(entries) != 1 {
			return invalid()
		}
		switch entries[0] {
		case "pending", "leased", "retry_wait", "completed", "failed", "cancelled":
			status = entries[0]
		default:
			return invalid()
		}
		delete(values, "status")
	}
	cursor, limit, ok := metadataQueryValues(values, 50)
	if !ok || cursor != "" && !boundedString(cursor, 1, 2048) {
		return invalid()
	}
	return cursor, limit, status, true
}
