package httpapi

import (
	"errors"
	"net/http"
	"net/url"

	"homebox/internal/store"
)

const reviewListPath = "/api/v1/ai/reviews"

// Review pages are protected private source, not public search or offline data.
func (a *authAPI) serveReviewReads(w http.ResponseWriter, r *http.Request, requestID string) bool {
	if r.URL.Path != reviewListPath {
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
		writeError(w, http.StatusBadRequest, "INVALID_REVIEW_URL", "Use the exact review list path and documented query parameters.", requestID)
		return true
	}
	if !requireNoBody(w, r, requestID) {
		return true
	}
	cursor, limit, filters, ok := reviewListQuery(w, r, requestID)
	if !ok {
		return true
	}
	token, _ := sessionToken(r)
	page, err := a.reviews.Page(r.Context(), token, cursor, limit, filters)
	switch {
	case err == nil:
		writeJSON(w, page)
	case errors.Is(err, store.ErrAuthentication), errors.Is(err, store.ErrPasswordChangeRequired):
		writeAuthError(w, err, requestID)
	case errors.Is(err, store.ErrInvalidCursor):
		writeError(w, http.StatusBadRequest, "INVALID_CURSOR", "Refresh the review list; its continuation is invalid, expired or differently scoped.", requestID)
	case errors.Is(err, store.ErrDomainInput):
		reviewQueryError(w, requestID)
	default:
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Review source is temporarily unavailable. Review the source and retry explicitly later.", requestID)
	}
	return true
}

func reviewQueryError(w http.ResponseWriter, requestID string) {
	writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use one valid review state, Item identity, bounded limit and opaque cursor.", requestID)
}

func reviewListQuery(w http.ResponseWriter, r *http.Request, requestID string) (string, int, store.ReviewFilters, bool) {
	invalid := func() (string, int, store.ReviewFilters, bool) {
		reviewQueryError(w, requestID)
		return "", 0, store.ReviewFilters{}, false
	}
	if len(r.URL.RawQuery) > 16<<10 {
		return invalid()
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalid()
	}
	var filters store.ReviewFilters
	if entries, present := values["state"]; present {
		if len(entries) != 1 {
			return invalid()
		}
		switch entries[0] {
		case "needs_review", "accepted", "corrected", "rejected":
			filters.State = entries[0]
		default:
			return invalid()
		}
		delete(values, "state")
	}
	if entries, present := values["item_id"]; present {
		if len(entries) != 1 || !boundedString(entries[0], 1, 128) {
			return invalid()
		}
		filters.ItemID = entries[0]
		delete(values, "item_id")
	}
	cursor, limit, ok := metadataQueryValues(values, 50)
	if !ok || cursor != "" && !boundedString(cursor, 1, 2048) {
		return invalid()
	}
	return cursor, limit, filters, true
}
