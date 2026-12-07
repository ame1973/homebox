package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"homebox/internal/store"
)

func reviewPatch(f reviewHTTPFixture, path, body, key, revision string) *httptest.ResponseRecorder {
	return respond(f.handler, domainRequest(http.MethodPatch, path, body, f.cookie, f.csrf, key, revision))
}

func reviewDecisionReply(t *testing.T, response *httptest.ResponseRecorder, revision string) store.Review {
	t.Helper()
	var value store.Review
	var fields map[string]json.RawMessage
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &value) != nil ||
		json.Unmarshal(response.Body.Bytes(), &fields) != nil || len(fields) != 13 || response.Header().Get("ETag") != revision ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("invalid review decision response: status %d body %s", response.Code, response.Body.String())
	}
	return value
}

func TestReviewHTTPDecisionUsesOriginalProofsAndFrozenReply(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	path := reviewListPath + "/c"
	originalBody := `{"action":"accept","item_revision":1}`
	first := reviewPatch(f, path, originalBody, "review-http-accept", `"1"`)
	accepted := reviewDecisionReply(t, first, `"2"`)
	t.Logf("REVIEW_HTTP_DECISION_CONTRACT %s", strings.TrimSpace(first.Body.String()))
	if accepted.ID != "c" || accepted.ItemID != f.other || accepted.State != "accepted" || accepted.EffectiveValue == nil || *accepted.EffectiveValue != "PrivateRejectedOCR" {
		t.Fatal("acceptance did not use the actual explicitly reviewed source", accepted)
	}
	stale := reviewPatch(f, path, `{"action":"reject","item_revision":1}`, "review-http-stale", `"2"`)
	expectError(t, stale, 409, "REVISION_CONFLICT")
	correctedResponse := reviewPatch(f, path, `{"action":"correct","corrected_value":"Corrected \u0000 家","item_revision":2}`, "review-http-correct", `"2"`)
	corrected := reviewDecisionReply(t, correctedResponse, `"3"`)
	t.Logf("REVIEW_HTTP_DECISION_CONTRACT %s", strings.TrimSpace(correctedResponse.Body.String()))
	if corrected.State != "corrected" || corrected.CorrectedValue == nil || *corrected.CorrectedValue != "Corrected \x00 家" ||
		corrected.EffectiveValue == nil || *corrected.EffectiveValue != *corrected.CorrectedValue || corrected.RawValue != "PrivateRejectedOCR" {
		t.Fatal("correction altered the exact review values", corrected)
	}
	rejectedResponse := reviewPatch(f, path, `{"action":"reject","item_revision":3}`, "review-http-reject", `"3"`)
	rejected := reviewDecisionReply(t, rejectedResponse, `"4"`)
	t.Logf("REVIEW_HTTP_DECISION_CONTRACT %s", strings.TrimSpace(rejectedResponse.Body.String()))
	if rejected.State != "rejected" || rejected.EffectiveValue != nil || rejected.CorrectedValue == nil || *rejected.CorrectedValue != "Corrected \x00 家" {
		t.Fatal("rejection lost private history or retained searchable effective text", rejected)
	}
	replay := reviewPatch(f, path, originalBody, "review-http-accept", `"1"`)
	if replay.Code != 200 || replay.Body.String() != first.Body.String() || replay.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Fatal("original-key reconciliation rebased the frozen review reply")
	}
	changed := reviewPatch(f, path, `{"action":"reject","item_revision":1}`, "review-http-accept", `"1"`)
	expectError(t, changed, 409, "IDEMPOTENCY_CONFLICT")
	page := reviewHTTPPage(t, reviewHTTPGet(f, reviewListPath+"?state=rejected&item_id="+f.other))
	if len(page.Data) != 1 || !reflect.DeepEqual(page.Data[0], rejected) {
		t.Fatal("frozen acknowledgement replaced the current review", page)
	}
}

func TestReviewHTTPCuratedDecisionUsesOriginalItemProof(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	catalog, err := store.NewCatalog(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	path := reviewListPath + "/title"
	invalid := `{"action":"correct","corrected_value":"` + strings.Repeat("😀", 301) + `","item_revision":1}`
	expectError(t, reviewPatch(f, path, invalid, "review-http-title-too-long", `"1"`), 422, "VALIDATION_ERROR")
	body := `{"action":"accept","item_revision":1}`
	first := reviewPatch(f, path, body, "review-http-title-accept", `"1"`)
	accepted := reviewDecisionReply(t, first, `"2"`)
	t.Logf("REVIEW_HTTP_CURATED_CONTRACT %s", strings.TrimSpace(first.Body.String()))
	if accepted.State != "accepted" || accepted.EffectiveValue == nil || *accepted.EffectiveValue != "PrivateTitle" {
		t.Fatal("curated title acceptance returned the wrong source", accepted)
	}
	item, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || item.Name != "PrivateTitle" || item.Revision != 2 {
		t.Fatal("curated title was not applied to the actual Item", item, err)
	}
	expectError(t, reviewPatch(f, path, `{"action":"reject","item_revision":1}`, "review-http-title-stale", `"2"`), 409, "REVISION_CONFLICT")
	correctedResponse := reviewPatch(f, path, `{"action":"correct","corrected_value":"Corrected \u0000 家","item_revision":2}`, "review-http-title-correct", `"2"`)
	corrected := reviewDecisionReply(t, correctedResponse, `"3"`)
	t.Logf("REVIEW_HTTP_CURATED_CONTRACT %s", strings.TrimSpace(correctedResponse.Body.String()))
	item, err = catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || item.Name != "Corrected \x00 家" || item.Revision != 3 || corrected.State != "corrected" {
		t.Fatal("curated title correction did not update the actual Item", item, corrected, err)
	}
	manual := "Manual override"
	item, err = catalog.Patch(t.Context(), f.cookie.Value, "review-http-title-manual", item.ID, item.Revision, store.ItemPatch{Name: &manual})
	if err != nil {
		t.Fatal(err)
	}
	rejectedResponse := reviewPatch(f, path, `{"action":"reject","item_revision":4}`, "review-http-title-reject", `"3"`)
	rejected := reviewDecisionReply(t, rejectedResponse, `"4"`)
	t.Logf("REVIEW_HTTP_CURATED_CONTRACT %s", strings.TrimSpace(rejectedResponse.Body.String()))
	after, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || after.Name != manual || after.Revision != item.Revision+1 || rejected.EffectiveValue != nil {
		t.Fatal("rejecting a candidate changed a separately curated title", after, rejected, err)
	}
	replay := reviewPatch(f, path, body, "review-http-title-accept", `"1"`)
	if replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() || replay.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Fatal("curated decision replay did not preserve the original response")
	}
}

func TestReviewHTTPClassificationRejectPreservesOriginalProofs(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	catalog, err := store.NewCatalog(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	original, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil {
		t.Fatal(err)
	}
	for index, field := range []string{"category", "tag"} {
		path := reviewListPath + "/" + field
		proof := original.Revision + int64(index)
		body := fmt.Sprintf(`{"action":"reject","item_revision":%d}`, proof)
		expectError(t, reviewPatch(f, path, fmt.Sprintf(`{"action":"accept","item_revision":%d}`, proof), "review-http-"+field+"-accept", `"1"`), 422, "VALIDATION_ERROR")
		expectError(t, reviewPatch(f, path, fmt.Sprintf(`{"action":"correct","corrected_value":"other","item_revision":%d}`, proof), "review-http-"+field+"-correct", `"1"`), 422, "VALIDATION_ERROR")
		if index > 0 {
			expectError(t, reviewPatch(f, path, `{"action":"reject","item_revision":1}`, "review-http-"+field+"-stale", `"1"`), 409, "REVISION_CONFLICT")
		}
		first := reviewPatch(f, path, body, "review-http-"+field+"-reject", `"1"`)
		value := reviewDecisionReply(t, first, `"2"`)
		t.Logf("REVIEW_HTTP_CLASSIFICATION_CONTRACT %s", strings.TrimSpace(first.Body.String()))
		if value.FieldKey != field || value.State != "rejected" || value.EffectiveValue != nil || value.RawValue != "Private"+strings.ToUpper(field[:1])+field[1:] {
			t.Fatal("classification rejection returned an unexpected response", value)
		}
		replay := reviewPatch(f, path, body, "review-http-"+field+"-reject", `"1"`)
		if replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() || replay.Header().Get("ETag") != first.Header().Get("ETag") {
			t.Fatal("classification reconciliation changed the original reply")
		}
	}
	actual, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || actual.Revision != original.Revision+2 || !reflect.DeepEqual(actual.ItemData, original.ItemData) {
		t.Fatal("classification rejection changed the curated Item", actual, err)
	}
}

func TestReviewHTTPDecisionRejectsInvalidAdmissionAndBody(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	path, body := reviewListPath+"/c", `{"action":"accept","item_revision":1}`
	request := func() *http.Request {
		return domainRequest(http.MethodPatch, path, body, f.cookie, f.csrf, "review-http-invalid", `"1"`)
	}
	for _, failure := range []struct {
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
		{"query", func(r *http.Request) { r.URL.RawQuery = "extra=1" }, 400, "INVALID_REVIEW_URL"},
		{"encoded path", func(r *http.Request) { r.URL.RawPath = reviewListPath + "/%63" }, 400, "INVALID_REVIEW_URL"},
		{"content encoding", func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }, 415, "UNSUPPORTED_MEDIA_TYPE"},
		{"media type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415, "UNSUPPORTED_MEDIA_TYPE"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			r := request()
			failure.modify(r)
			expectError(t, respond(f.handler, r), failure.status, failure.code)
		})
	}
	for _, invalid := range []struct {
		body   string
		status int
		code   string
	}{
		{`{}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept"}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":0}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1.5}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":9007199254740992}`, 422, "VALIDATION_ERROR"},
		{`{"action":"correct","item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"correct","corrected_value":"","item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","corrected_value":"unreviewed","item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"reject","corrected_value":null,"item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"undo","item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"extra":true}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","action":"reject","item_revision":1}`, 400, "INVALID_JSON"},
		{`{"action":"correct","corrected_value":"\ud800","item_revision":1}`, 400, "INVALID_JSON"},
	} {
		r := domainRequest(http.MethodPatch, path, invalid.body, f.cookie, f.csrf, "review-http-invalid", `"1"`)
		expectError(t, respond(f.handler, r), invalid.status, invalid.code)
	}
	page := reviewHTTPPage(t, reviewHTTPGet(f, reviewListPath+"?state=rejected&item_id="+f.other))
	if len(page.Data) != 1 || page.Data[0].Revision != 1 || page.Data[0].EffectiveValue != nil {
		t.Fatal("invalid HTTP attempts changed the review")
	}
}

func TestReviewHTTPDecisionRevalidatesSessionAfterBodyReading(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	r := domainRequest(http.MethodPatch, reviewListPath+"/c", `{"action":"accept","item_revision":1}`, f.cookie, f.csrf, "review-http-revoked", `"1"`)
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "review-http-revoke-body"); err != nil {
			t.Fatal(err)
		}
	}})
	expectError(t, respond(f.handler, r), 401, "AUTHENTICATION_REQUIRED")
	cookie, csrf := testCredentials(t, f.auth, changedPassword)
	f.cookie, f.csrf = cookie, csrf
	page := reviewHTTPPage(t, reviewHTTPGet(f, reviewListPath+"?state=rejected&item_id="+f.other))
	if len(page.Data) != 1 || page.Data[0].Revision != 1 {
		t.Fatal("revoked request changed the candidate")
	}
}

func TestReviewHTTPDecisionEnforcesUnicodeAndBodyBudgets(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	path := reviewListPath + "/c"
	tooLong := `{"action":"correct","corrected_value":"` + strings.Repeat(`😀`, 10001) + `","item_revision":1}`
	expectError(t, reviewPatch(f, path, tooLong, "review-http-too-long", `"1"`), 422, "VALIDATION_ERROR")
	oversized := `{"action":"correct","corrected_value":"` + strings.Repeat("x", reviewDecisionBodyLimit) + `","item_revision":1}`
	expectError(t, reviewPatch(f, path, oversized, "review-http-too-large", `"1"`), 413, "BODY_TOO_LARGE")
	maximum := `{"action":"correct","corrected_value":"` + strings.Repeat(`😀`, 10000) + `","item_revision":1}`
	value := reviewDecisionReply(t, reviewPatch(f, path, maximum, "review-http-max-correction", `"1"`), `"2"`)
	if value.CorrectedValue == nil || *value.CorrectedValue != strings.Repeat("😀", 10000) || value.EffectiveValue == nil || *value.EffectiveValue != *value.CorrectedValue {
		t.Fatal("bounded Unicode correction was truncated or changed")
	}
}

func TestReviewHTTPDecisionThroughVerifiedTLS(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	server := httptest.NewUnstartedServer(nil)
	origin := "https://" + server.Listener.Addr().String()
	handler, err := New(Config{Auth: f.auth, PublicOrigin: origin, Assets: fstest.MapFS{"index.html": {Data: []byte("<main>App</main>")}}})
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.Config.Handler = handler
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 10 * time.Second
	send := func() (*http.Response, []byte) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, server.URL+reviewListPath+"/c", bytes.NewBufferString(`{"action":"accept","item_revision":1}`))
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(f.cookie)
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", f.csrf)
		r.Header.Set("Idempotency-Key", "review-tls-explicit-key")
		r.Header.Set("X-HomeBox-Client-Version", supportedClientVersion+"-dev")
		r.Header.Set("If-Match", `"1"`)
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		if closeErr := response.Body.Close(); err != nil || closeErr != nil {
			t.Fatal("read TLS response", err, closeErr)
		}
		return response, body
	}
	response, body := send()
	var value store.Review
	if response.StatusCode != 200 || response.TLS == nil || len(response.TLS.VerifiedChains) == 0 ||
		response.Header.Get("ETag") != `"2"` || response.Header.Get("Cache-Control") != "no-store" ||
		response.Header.Get("Strict-Transport-Security") == "" || json.Unmarshal(body, &value) != nil || value.State != "accepted" ||
		value.EffectiveValue == nil || *value.EffectiveValue != "PrivateRejectedOCR" {
		t.Fatal("verified TLS did not preserve the authorized review response")
	}
	if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "review-tls-logout"); err != nil {
		t.Fatal(err)
	}
	response, body = send()
	if response.StatusCode != 401 || bytes.Contains(body, []byte("PrivateRejectedOCR")) {
		t.Fatal("revoked TLS session received a frozen private response")
	}
}

func FuzzReviewDecisionBody(f *testing.F) {
	for _, body := range []string{`{"action":"accept","item_revision":1}`, `{"action":"correct","corrected_value":"家","item_revision":2}`,
		`{"action":"accept","item_revision":1,"category_path":[{"id":"leaf","name":"家","revision":1}]}`,
		`{"action":"accept","item_revision":1,"tag_target":{"id":"tag","name":"家","revision":1}}`,
		`{"action":"accept","item_revision":1,"tag_target":{"id":"tag","name":"家","revision":1,"revision":2}}`,
		`{"action":"accept","item_revision":1,"category_path":[{"id":"leaf","name":"家","revision":1,"revision":2}]}`,
		`{"action":"correct","item_revision":1}`, `{"action":"reject","corrected_value":null,"item_revision":1}`,
		`{"action":"accept","action":"reject","item_revision":1}`, `{"action":"accept","item_revision":9007199254740992}`} {
		f.Add(body)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > reviewDecisionBodyLimit+1 {
			t.Skip()
		}
		r := apiRequest(http.MethodPatch, reviewListPath+"/c", body)
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		value, ok := readReviewDecision(response, r, "request")
		if !ok {
			if response.Code != 400 && response.Code != 413 && response.Code != 422 {
				t.Fatal("invalid review body returned an unexpected status", response.Code)
			}
			return
		}
		if value.ItemRevision < 1 || value.ItemRevision > maxJSONInteger {
			t.Fatal("review parser accepted an unsafe Item revision")
		}
		if value.CategoryPath != nil {
			if value.Action == "reject" || len(value.CategoryPath) == 0 || len(value.CategoryPath) > store.MaxReviewCategoryPath {
				t.Fatal("review parser accepted an invalid Category path")
			}
			seen := make(map[string]bool, len(value.CategoryPath))
			for _, category := range value.CategoryPath {
				if !boundedString(category.ID, 1, 128) || !boundedString(category.Name, 1, 200) ||
					category.Revision < 1 || category.Revision > maxJSONInteger || seen[category.ID] {
					t.Fatal("review parser accepted an invalid Category proof")
				}
				seen[category.ID] = true
			}
		}
		if value.TagTarget != nil {
			if value.Action == "reject" || value.CategoryPath != nil || !boundedString(value.TagTarget.ID, 1, 128) ||
				!boundedString(value.TagTarget.Name, 1, 200) || value.TagTarget.Revision < 1 || value.TagTarget.Revision > maxJSONInteger {
				t.Fatal("review parser accepted an invalid Tag target")
			}
		}
		switch value.Action {
		case "accept", "reject":
			if value.CorrectedValue != nil {
				t.Fatal("review parser accepted an unintended correction")
			}
		case "correct":
			if value.CorrectedValue == nil || !boundedString(*value.CorrectedValue, 1, 10000) {
				t.Fatal("review parser accepted an invalid correction")
			}
		default:
			t.Fatal("review parser accepted an unknown action")
		}
	})
}

func TestReviewHTTPDecisionFailsClosedForMissingUnsupportedAndCorruptSource(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	body := `{"action":"accept","item_revision":1}`
	expectError(t, reviewPatch(f, reviewListPath+"/missing", body, "review-http-missing", `"1"`), 404, "NOT_FOUND")
	expectError(t, reviewPatch(f, reviewListPath+"/category", body, "review-http-category", `"1"`), 422, "VALIDATION_ERROR")
	corrupt := newReviewHTTPFixture(t, true)
	response := reviewPatch(corrupt, reviewListPath+"/b", body, "review-http-corrupt", `"1"`)
	expectError(t, response, 503, "SERVICE_UNAVAILABLE")
	if strings.Contains(response.Body.String(), "SupersededPrivateRaw") || strings.Contains(response.Body.String(), "ApprovedCorrection") {
		t.Fatal("corrupt review exposed private source in an error")
	}
}

func TestReviewHTTPDecisionResourceMethods(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	path := reviewListPath + "/c"
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodDelete} {
		r := domainRequest(method, path, "", f.cookie, f.csrf, "review-http-wrong-method", `"1"`)
		response := respond(f.handler, r)
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodPatch {
			t.Fatal("review resource advertised an unsupported method", method)
		}
	}
}
