package httpapi

import (
	"errors"
	"net/http"

	"homebox/internal/store"
)

// Unit-identifier discovery is a live read, not physical-presence evidence.
func (a *authAPI) serveUnitIdentifierSearch(w http.ResponseWriter, r *http.Request, requestID string) bool {
	if r.URL.Path != "/api/v1/search/unit-identifiers" {
		return false
	}
	if !a.requireAdmin(w, r, requestID) {
		return true
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "The method is not supported for this route.", requestID)
		return true
	}
	if r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use the exact lookup path without URL parameters.", requestID)
		return true
	}
	value, cursor, limit, ok := readUnitIdentifierSearchBody(w, r, requestID)
	if !ok {
		return true
	}
	token, _ := sessionToken(r)
	matches, err := a.catalog.SearchUnitIdentifierSummaries(r.Context(), token, value, cursor, limit)
	if errors.Is(err, store.ErrDomainInput) {
		unitIdentifierSearchValidation(w, requestID)
	} else if err != nil {
		writeCatalogError(w, err, requestID)
	} else {
		writeJSON(w, matches)
	}
	return true
}

const unitIdentifierSearchBodyLimit = 128 << 10

func unitIdentifierSearchValidation(w http.ResponseWriter, requestID string) {
	writeError(w, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Use one exact Unit identifier and a bounded limit and cursor.", requestID)
}

func readUnitIdentifierSearchBody(w http.ResponseWriter, r *http.Request, requestID string) (string, string, int, bool) {
	invalid := func() (string, string, int, bool) {
		unitIdentifierSearchValidation(w, requestID)
		return "", "", 0, false
	}
	values, ok := readJSONObject(w, r, requestID, unitIdentifierSearchBodyLimit, "value", "cursor", "limit")
	if !ok {
		return "", "", 0, false
	}
	value, ok := jsonString(values["value"], 1, 10000)
	if !ok {
		return invalid()
	}
	cursor, limit := "", 50
	if raw, present := values["cursor"]; present {
		parsed, valid := jsonString(raw, 1, 2048)
		if !valid || len(*parsed) > 2048 {
			return invalid()
		}
		cursor = *parsed
	}
	if raw, present := values["limit"]; present {
		parsed, valid := exactSafeInteger(raw)
		if !valid || parsed < 1 || parsed > 100 {
			return invalid()
		}
		limit = int(parsed)
	}
	return *value, cursor, limit, true
}
