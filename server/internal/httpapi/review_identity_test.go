package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"homebox/internal/store"
)

const reviewIdentityPath = "/api/v1/ai/reviews-by-identity"

func TestReviewIdentityHTTPDecidesExactRetainedIDs(t *testing.T) {
	ids := []string{"legacy/review\x00😀", "\x00", ".", "..", "new", "tree", `back\slash`, "literal%2F", "name+plus", "semi;colon", "quote'group", "star*value", "paren(value)", "space here", "question?hash#", strings.Repeat("界", 128)}
	f := newReviewHTTPFixtureWithIDs(t, false, ids)
	for index, id := range ids {
		path := reviewIdentityPath + "?id=" + url.QueryEscape(id)
		body := fmt.Sprintf(`{"action":"accept","item_revision":%d}`, index+1)
		key := fmt.Sprintf("exact-review-decision-%02d", index)
		first := reviewPatch(f, path, body, key, `"1"`)
		value := reviewDecisionReply(t, first, `"2"`)
		t.Logf("REVIEW_IDENTITY_CONTRACT %s", strings.TrimSpace(first.Body.String()))
		if value.ID != id || value.ItemID != f.other || value.RawValue != "Exact retained candidate" || value.State != "accepted" || value.EffectiveValue == nil || *value.EffectiveValue != value.RawValue {
			t.Fatalf("exact review identity or decision changed for %q", id)
		}
		replay := reviewPatch(f, path, body, key, `"1"`)
		if replay.Code != http.StatusOK || replay.Header().Get("ETag") != first.Header().Get("ETag") || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) {
			t.Fatalf("exact original acknowledgement changed for %q", id)
		}
	}
	catalog, err := store.NewCatalog(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || item.Revision != int64(len(ids)+1) {
		t.Fatal("exact decisions did not update the actual Item aggregate", item, err)
	}
}

func TestReviewIdentityHTTPInterchangesOriginalReceiptsAcrossRoutes(t *testing.T) {
	for _, aliasFirst := range []bool{false, true} {
		t.Run(strconv.FormatBool(aliasFirst), func(t *testing.T) {
			f := newReviewHTTPFixture(t, false)
			path, alias := reviewListPath+"/c", reviewIdentityPath+"?id=c"
			if aliasFirst {
				path, alias = alias, path
			}
			body, key := `{"action":"accept","item_revision":1}`, "exact-review-cross-form"
			first := reviewPatch(f, path, body, key, `"1"`)
			reviewDecisionReply(t, first, `"2"`)
			other := reviewPatch(f, alias, body, key, `"1"`)
			if other.Code != http.StatusOK || other.Header().Get("ETag") != first.Header().Get("ETag") || !bytes.Equal(other.Body.Bytes(), first.Body.Bytes()) {
				t.Fatal("path and exact identity did not share the original receipt")
			}
			for _, test := range []struct{ target, body, revision string }{
				{reviewIdentityPath + "?id=a", body, `"1"`}, {alias, body, `"2"`}, {alias, `{"action":"reject","item_revision":1}`, `"1"`},
			} {
				expectError(t, reviewPatch(f, test.target, test.body, key, test.revision), 409, "IDEMPOTENCY_CONFLICT")
			}
			rejected := reviewPatch(f, alias, `{"action":"reject","item_revision":2}`, "exact-review-later-reject", `"2"`)
			if value := reviewDecisionReply(t, rejected, `"3"`); value.State != "rejected" || value.EffectiveValue != nil {
				t.Fatal("later explicit review was not applied")
			}
			catalog, err := store.NewCatalog(f.auth)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := catalog.Delete(t.Context(), f.cookie.Value, "exact-review-delete-owner", f.other, 3); err != nil {
				t.Fatal(err)
			}
			f.cookie, f.csrf = testCredentials(t, f.auth, changedPassword)
			replayed := reviewPatch(f, alias, body, key, `"1"`)
			if replayed.Code != http.StatusOK || replayed.Header().Get("ETag") != `"2"` || !bytes.Equal(replayed.Body.Bytes(), first.Body.Bytes()) {
				t.Fatal("fresh-session original receipt depended on removed source")
			}
			if _, err := catalog.Get(t.Context(), f.cookie.Value, f.other); err == nil {
				t.Fatal("original-key reconciliation recreated the deleted Item")
			}
		})
	}
}

func TestReviewIdentityHTTPAppliesExplicitClassificationTargets(t *testing.T) {
	for _, field := range []string{"category", "tag"} {
		t.Run(field, func(t *testing.T) {
			f := newReviewHTTPFixture(t, false, 0, 1)
			taxonomy, err := store.NewTaxonomy(f.auth)
			if err != nil {
				t.Fatal(err)
			}
			input := store.ReviewDecision{Action: "accept", ItemRevision: 1}
			switch field {
			case "category":
				target, err := taxonomy.CreateCategory(t.Context(), f.cookie.Value, "exact-review-category-target", 0, store.CategoryCreate{Name: "Selected"})
				if err != nil {
					t.Fatal(err)
				}
				input.CategoryPath = []store.ReviewCategoryProof{{ID: target.ID, Name: target.Name, Revision: target.Revision}}
			case "tag":
				target, err := taxonomy.CreateTag(t.Context(), f.cookie.Value, "exact-review-tag-target", "Selected")
				if err != nil {
					t.Fatal(err)
				}
				input.TagTarget = &store.ReviewTagProof{ID: target.ID, Name: target.Name, Revision: target.Revision}
			}
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			key := "exact-review-classification-" + field
			first := reviewPatch(f, reviewIdentityPath+"?id="+field, string(encoded), key, `"1"`)
			value := reviewDecisionReply(t, first, `"2"`)
			if value.FieldKey != field || value.State != "accepted" || value.EffectiveValue == nil || *value.EffectiveValue != value.RawValue {
				t.Fatal("exact identity applied the wrong classification review")
			}
			replay := reviewPatch(f, reviewListPath+"/"+field, string(encoded), key, `"1"`)
			if replay.Code != http.StatusOK || !bytes.Equal(first.Body.Bytes(), replay.Body.Bytes()) || replay.Header().Get("ETag") != `"2"` {
				t.Fatal("classification target receipt was not shared across routes")
			}
			catalog, err := store.NewCatalog(f.auth)
			if err != nil {
				t.Fatal(err)
			}
			item, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
			if err != nil || item.Revision != 2 {
				t.Fatal("classification decision did not touch its actual Item", item, err)
			}
			if field == "category" && (item.CategoryID == nil || *item.CategoryID != input.CategoryPath[0].ID) {
				t.Fatal("Category decision did not assign its explicit target")
			}
			if field == "tag" {
				page, err := catalog.PageTags(t.Context(), f.cookie.Value, f.other, "", 50)
				if err != nil || len(page.Data) != 1 || page.Data[0].ID != input.TagTarget.ID {
					t.Fatal("Tag decision did not retain its explicit target", page, err)
				}
			}
		})
	}
}

func TestReviewIdentityHTTPStrictQueryAndAdmission(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	path := reviewIdentityPath + "?id=c"
	body := `{"action":"reject","item_revision":1}`
	for _, suffix := range []string{"", "?", "?id=", "?id=c&id=a", "?id=%ff", "?id=%", "?id=c;extra=x", "?id=c&extra=1", "?id=" + url.QueryEscape(strings.Repeat("界", 129)), "?id=c&" + strings.Repeat("x", 16<<10)} {
		expectError(t, reviewPatch(f, reviewIdentityPath+suffix, body, "exact-review-invalid-query", `"1"`), 400, "INVALID_QUERY")
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPut, http.MethodDelete} {
		response := respond(f.handler, domainRequest(method, path, "", f.cookie, f.csrf, "exact-review-method", `"1"`))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodPatch {
			t.Fatal("exact review route advertised another method")
		}
	}
	for _, test := range []struct {
		name   string
		modify func(*http.Request)
		status int
		code   string
	}{
		{"session", func(r *http.Request) { r.Header.Del("Cookie") }, 401, "AUTHENTICATION_REQUIRED"},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "https://foreign.test") }, 403, "ORIGIN_REJECTED"},
		{"csrf", func(r *http.Request) { r.Header.Del("X-CSRF-Token") }, 403, "CSRF_REJECTED"},
		{"version", func(r *http.Request) { r.Header.Set("X-HomeBox-Client-Version", "0.0.1") }, 426, "CLIENT_UPGRADE_REQUIRED"},
		{"key", func(r *http.Request) { r.Header.Del("Idempotency-Key") }, 400, "INVALID_IDEMPOTENCY_KEY"},
		{"revision", func(r *http.Request) { r.Header.Del("If-Match") }, 409, "PRECONDITION_REQUIRED"},
		{"revision syntax", func(r *http.Request) { r.Header.Set("If-Match", `W/"1"`) }, 400, "INVALID_REVISION"},
		{"encoded path", func(r *http.Request) { r.URL.RawPath = "/api/v1/ai/%72eviews-by-identity" }, 400, "INVALID_REVIEW_URL"},
		{"encoding", func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }, 415, "UNSUPPORTED_MEDIA_TYPE"},
		{"media type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415, "UNSUPPORTED_MEDIA_TYPE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := domainRequest(http.MethodPatch, path, body, f.cookie, f.csrf, "exact-review-admission", `"1"`)
			test.modify(r)
			expectError(t, respond(f.handler, r), test.status, test.code)
		})
	}
	for _, invalid := range []struct {
		body   string
		status int
		code   string
	}{
		{`{}`, 422, "VALIDATION_ERROR"}, {`{"action":"accept"}`, 422, "VALIDATION_ERROR"},
		{`{"action":"reject","item_revision":1,"extra":true}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","action":"reject","item_revision":1}`, 400, "INVALID_JSON"},
	} {
		expectError(t, reviewPatch(f, path, invalid.body, "exact-review-invalid-body", `"1"`), invalid.status, invalid.code)
	}
	expectError(t, reviewPatch(f, reviewIdentityPath+"?id=missing", body, "exact-review-missing", `"1"`), 404, "NOT_FOUND")
}

func TestReviewIdentityHTTPRequiresCompletedPasswordChange(t *testing.T) {
	auth := newTestAuth(t)
	setupAccount(t, auth, false)
	cookie, csrf := testCredentials(t, auth, initialPassword)
	response := respond(authHandler(t, auth), domainRequest(http.MethodPatch, reviewIdentityPath+"?id=any", `{"action":"reject","item_revision":1}`, cookie, csrf, "exact-review-password-gate", `"1"`))
	expectError(t, response, 403, "PASSWORD_CHANGE_REQUIRED")
	if response.Header().Get("ETag") != "" {
		t.Fatal("incomplete session received a review proof")
	}
}

func TestReviewIdentityHTTPRevalidatesAfterBodyReading(t *testing.T) {
	for _, state := range []string{"revoked", "changed Item"} {
		t.Run(state, func(t *testing.T) {
			f := newReviewHTTPFixture(t, false)
			request := domainRequest(http.MethodPatch, reviewIdentityPath+"?id=c", `{"action":"accept","item_revision":1}`, f.cookie, f.csrf, "exact-review-after-body", `"1"`)
			request.Body = io.NopCloser(&beforeRead{Reader: request.Body, before: func() {
				if state == "revoked" {
					if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "exact-review-late-logout"); err != nil {
						t.Fatal(err)
					}
					return
				}
				catalog, err := store.NewCatalog(f.auth)
				if err != nil {
					t.Fatal(err)
				}
				name := "Changed before decision"
				if _, err = catalog.Patch(t.Context(), f.cookie.Value, "exact-review-late-item", f.other, 1, store.ItemPatch{Name: &name}); err != nil {
					t.Fatal(err)
				}
			}})
			response := respond(f.handler, request)
			if state == "revoked" {
				expectError(t, response, 401, "AUTHENTICATION_REQUIRED")
			} else {
				expectError(t, response, 409, "REVISION_CONFLICT")
			}
			if response.Header().Get("ETag") != "" || strings.Contains(response.Body.String(), "PrivateRejectedOCR") {
				t.Fatal("failed decision exposed a private response or revision")
			}
		})
	}
}
