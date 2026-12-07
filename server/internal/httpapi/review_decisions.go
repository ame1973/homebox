package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"homebox/internal/store"
)

const reviewDecisionBodyLimit = 128 << 10
const reviewIdentityDecisionPath = "/api/v1/ai/reviews-by-identity"

// Classification application requires an exact reviewed Category path or Tag.
func (a *authAPI) serveReviewDecision(w http.ResponseWriter, r *http.Request, requestID string) bool {
	identity := r.URL.Path == reviewIdentityDecisionPath
	id := ""
	if !identity {
		prefix := reviewListPath + "/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			return false
		}
		id = strings.TrimPrefix(r.URL.Path, prefix)
		if id == "" || strings.Contains(id, "/") {
			return false
		}
	}
	if !a.requireAdmin(w, r, requestID) {
		return true
	}
	if r.Method != http.MethodPatch {
		w.Header().Set("Allow", http.MethodPatch)
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "The method is not supported for this route.", requestID)
		return true
	}
	if r.URL.RawPath != "" || !identity && (r.URL.RawQuery != "" || r.URL.ForceQuery || strings.ContainsAny(id, "\\\x00") || id == "." || id == ".." || !boundedString(id, 1, 128)) {
		writeError(w, http.StatusBadRequest, "INVALID_REVIEW_URL", "Use an exact review path and only documented parameters.", requestID)
		return true
	}
	if identity {
		var ok bool
		id, ok = exactIdentityQuery(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "INVALID_QUERY", "Use one exact review identity in the id query parameter.", requestID)
			return true
		}
	}
	revision, _, ok := resourceRevision(w, r, requestID, true)
	if !ok {
		return true
	}
	input, ok := readReviewDecision(w, r, requestID)
	if !ok {
		return true
	}
	token, _ := sessionToken(r)
	value, err := a.reviews.Decide(r.Context(), token, r.Header.Get("Idempotency-Key"), id, revision, input)
	if err != nil {
		writeReviewDecisionError(w, err, requestID)
		return true
	}
	w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(value.Revision, 10)))
	writeJSON(w, value)
	return true
}

func reviewDecisionValidation(w http.ResponseWriter, requestID string) bool {
	writeError(w, http.StatusUnprocessableEntity, "VALIDATION_ERROR", "Supply a valid review action, Item proof and any required reviewed classification target.", requestID)
	return false
}

func readReviewClassificationProof(w http.ResponseWriter, requestID string, raw []byte) (store.ReviewTagProof, bool) {
	fields, ok := parseJSONObject(w, requestID, raw, "id", "name", "revision")
	if !ok {
		return store.ReviewTagProof{}, false
	}
	id, validID := jsonString(fields["id"], 1, 128)
	name, validName := jsonString(fields["name"], 1, 200)
	revision, validRevision := exactSafeInteger(fields["revision"])
	if !validID || !validName || !validRevision || revision < 1 {
		return store.ReviewTagProof{}, reviewDecisionValidation(w, requestID)
	}
	return store.ReviewTagProof{ID: *id, Name: *name, Revision: revision}, true
}

func readReviewDecision(w http.ResponseWriter, r *http.Request, requestID string) (store.ReviewDecision, bool) {
	values, ok := readJSONObject(w, r, requestID, reviewDecisionBodyLimit, "action", "corrected_value", "item_revision", "category_path", "tag_target")
	if !ok {
		return store.ReviewDecision{}, false
	}
	action, ok := jsonString(values["action"], 1, 7)
	if !ok || *action != "accept" && *action != "correct" && *action != "reject" {
		return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
	}
	revision, ok := exactSafeInteger(values["item_revision"])
	if !ok || revision < 1 {
		return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
	}
	input := store.ReviewDecision{Action: *action, ItemRevision: revision}
	raw, present := values["corrected_value"]
	if input.Action == "correct" {
		if !present {
			return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
		}
		input.CorrectedValue, ok = jsonString(raw, 1, 10000)
		if !ok {
			return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
		}
	} else if present {
		return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
	}
	if raw, present := values["category_path"]; present {
		var entries []json.RawMessage
		if input.Action == "reject" || len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &entries) != nil || len(entries) == 0 || len(entries) > store.MaxReviewCategoryPath {
			return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
		}
		input.CategoryPath = make([]store.ReviewCategoryProof, 0, len(entries))
		seen := make(map[string]bool, len(entries))
		for _, entry := range entries {
			proof, ok := readReviewClassificationProof(w, requestID, entry)
			if !ok {
				return store.ReviewDecision{}, false
			}
			if seen[proof.ID] {
				return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
			}
			seen[proof.ID] = true
			input.CategoryPath = append(input.CategoryPath, store.ReviewCategoryProof(proof))
		}
	}
	if raw, present := values["tag_target"]; present {
		if input.Action == "reject" || input.CategoryPath != nil {
			return store.ReviewDecision{}, reviewDecisionValidation(w, requestID)
		}
		proof, ok := readReviewClassificationProof(w, requestID, raw)
		if !ok {
			return store.ReviewDecision{}, false
		}
		input.TagTarget = &proof
	}
	return input, true
}

func writeReviewDecisionError(w http.ResponseWriter, err error, requestID string) {
	status, code, message := http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Review data is temporarily unavailable. Review the source and retry explicitly later."
	switch {
	case errors.Is(err, store.ErrAuthentication), errors.Is(err, store.ErrPasswordChangeRequired), errors.Is(err, store.ErrIdempotencyConflict):
		writeAuthError(w, err, requestID)
		return
	case errors.Is(err, store.ErrDomainInput):
		reviewDecisionValidation(w, requestID)
		return
	case errors.Is(err, store.ErrNotFound):
		status, code, message = http.StatusNotFound, "NOT_FOUND", "The review, owning Item or selected classification does not exist."
	case errors.Is(err, store.ErrPreconditionRequired):
		status, code, message = http.StatusConflict, "PRECONDITION_REQUIRED", "Send the original review and Item revisions."
	case errors.Is(err, store.ErrRevisionConflict):
		status, code, message = http.StatusConflict, "REVISION_CONFLICT", "The reviewed candidate, Item or selected classification changed. Refresh and review before submitting again."
	case errors.Is(err, store.ErrIdempotencyExpired):
		status, code, message = http.StatusConflict, "IDEMPOTENCY_EXPIRED", "The original acknowledgement expired. Review current state before using a new key."
	}
	writeError(w, status, code, message, requestID)
}
