package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"homebox/internal/store"
)

func jobHTTPFixture(t *testing.T, extra int, corrupt bool, ids ...string) reviewHTTPFixture {
	t.Helper()
	return newReviewHTTPFixtureWithSeed(t, false, nil, func(tx *sql.Tx, item string) error {
		ctx := t.Context()
		if _, err := tx.ExecContext(ctx, `INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at)
 VALUES('job-image','PrivateStorageKey',?,'image/png',1,1,1,'2026-11-27T00:00:00Z')`, strings.Repeat("a", 64)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO projection_revisions VALUES('media','job-image',1)"); err != nil {
			return err
		}
		for _, value := range []struct{ id, kind, status string }{
			{"a", "ocr", "pending"}, {"b", "embedding", "leased"}, {"c", "classification", "retry_wait"},
			{"d", "rebuild", "completed"}, {"e", "ocr", "failed"}, {"f", "classification", "cancelled"},
		} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO ai_jobs(id,kind,item_id,status,available_at,created_at,updated_at)
 VALUES(?,?,?,?,'2026-11-27T00:00:00Z','2026-11-27T00:00:00Z','2026-11-27T00:00:00Z')`, value.id, value.kind, item, value.status); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ai_jobs SET item_id=NULL,media_id='job-image',model_id=?,model_revision=?,
 content_sha256=?,attempts=7,priority=31,lease_owner='PrivateLeaseOwner',lease_expires_at='2026-11-27T00:00:00Z',
 params_hash='PrivateParams',error_message='PrivateErrorToken' WHERE id='b'`, "model\x00家", "rev/😀", strings.Repeat("b", 64)); err != nil {
			return err
		}
		if corrupt {
			if _, err := tx.ExecContext(ctx, "UPDATE ai_jobs SET available_at='invalid-private-time' WHERE id='b'"); err != nil {
				return err
			}
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO ai_jobs(id,kind,item_id,status,available_at,created_at,updated_at)
 VALUES(?,'ocr',?,'failed','2026-11-27T00:00:00Z','2026-11-27T00:00:00Z','2026-11-27T00:00:00Z')`, id, item); err != nil {
				return err
			}
		}
		for i := 0; i < extra; i++ {
			if _, err := tx.ExecContext(ctx, `INSERT INTO ai_jobs(id,kind,item_id,status,available_at,created_at,updated_at)
 VALUES(?,'ocr',?,'pending','2026-11-27T00:00:00Z','2026-11-27T00:00:00Z','2026-11-27T00:00:00Z')`, fmt.Sprintf("job-%03d", i), item); err != nil {
				return err
			}
		}
		return nil
	})
}

func jobHTTPGet(f reviewHTTPFixture, path string) *httptest.ResponseRecorder {
	return respond(f.handler, domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", ""))
}

func jobHTTPPage(t *testing.T, response *httptest.ResponseRecorder) store.AIJobStatusPage {
	t.Helper()
	var page store.AIJobStatusPage
	var fields map[string]json.RawMessage
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil || json.Unmarshal(response.Body.Bytes(), &fields) != nil ||
		len(fields) != 2 || fields["next_cursor"] == nil || page.Data == nil || response.Header().Get("ETag") != "" ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("invalid job HTTP page: status %d", response.Code)
	}
	for _, private := range []string{"PrivateStorageKey", "PrivateLeaseOwner", "PrivateParams", "PrivateErrorToken", "PrivatePendingOCR", `"revision":`, `"error_message":`, `"lease_owner":`} {
		if strings.Contains(response.Body.String(), private) {
			t.Fatal("job status leaked unrelated private source or invented a revision", private)
		}
	}
	return page
}

func TestAIJobHTTPPagesExposeStatusAndScopedContinuations(t *testing.T) {
	f := jobHTTPFixture(t, 2, false)
	firstResponse := jobHTTPGet(f, "/api/v1/ai/jobs?limit=1")
	t.Logf("AI_JOB_HTTP_CONTRACT %s", strings.TrimSpace(firstResponse.Body.String()))
	first := jobHTTPPage(t, firstResponse)
	if len(first.Data) != 1 || first.Data[0].ID != "a" || first.Data[0].Status != "pending" || first.NextCursor == nil {
		t.Fatal("first job source or cursor was lost", first)
	}
	secondResponse := jobHTTPGet(f, "/api/v1/ai/jobs?limit=1&cursor="+url.QueryEscape(*first.NextCursor))
	t.Logf("AI_JOB_HTTP_CONTRACT %s", strings.TrimSpace(secondResponse.Body.String()))
	second := jobHTTPPage(t, secondResponse)
	if len(second.Data) != 1 || second.Data[0].ID != "b" || second.Data[0].ItemID != nil || second.Data[0].MediaID == nil ||
		*second.Data[0].MediaID != "job-image" || second.Data[0].ModelID == nil || *second.Data[0].ModelID != "model\x00家" ||
		second.Data[0].ContentSHA256 == nil || *second.Data[0].ContentSHA256 != strings.Repeat("b", 64) ||
		second.Data[0].Priority != 31 || !second.Data[0].HasErrorMessage {
		t.Fatal("nullable or retained job claims changed", second)
	}
	filteredResponse := jobHTTPGet(f, "/api/v1/ai/jobs?status=failed")
	t.Logf("AI_JOB_HTTP_CONTRACT %s", strings.TrimSpace(filteredResponse.Body.String()))
	filtered := jobHTTPPage(t, filteredResponse)
	if len(filtered.Data) != 1 || filtered.Data[0].ID != "e" || filtered.Data[0].Status != "failed" || filtered.NextCursor != nil {
		t.Fatal("status filter selected a different source", filtered)
	}
	for _, path := range []string{
		"/api/v1/ai/jobs?status=pending&limit=1&cursor=" + url.QueryEscape(*first.NextCursor),
		"/api/v1/ai/jobs?limit=2&cursor=" + url.QueryEscape(*first.NextCursor),
		"/api/v1/ai/jobs?limit=1&cursor=" + url.QueryEscape(*first.NextCursor+"x"),
	} {
		expectError(t, jobHTTPGet(f, path), http.StatusBadRequest, "INVALID_CURSOR")
	}
	f.cookie, f.csrf = testCredentials(t, f.auth, changedPassword)
	continued := jobHTTPPage(t, jobHTTPGet(f, "/api/v1/ai/jobs?limit=1&cursor="+url.QueryEscape(*first.NextCursor)))
	if len(continued.Data) != 1 || continued.Data[0].ID != "b" {
		t.Fatal("fresh same-principal session could not continue", continued)
	}
}

func TestAIJobHTTPDefaultPagesCompleteActualSources(t *testing.T) {
	f := jobHTTPFixture(t, 205, false)
	cursor, count := "", 0
	seen := make(map[string]bool)
	for {
		path := "/api/v1/ai/jobs"
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		page := jobHTTPPage(t, jobHTTPGet(f, path))
		if len(page.Data) == 0 || len(page.Data) > 50 || count == 0 && len(page.Data) != 50 {
			t.Fatal("default job page size was not respected", len(page.Data))
		}
		for _, value := range page.Data {
			if seen[value.ID] {
				t.Fatal("job continuation repeated an identity", value.ID)
			}
			seen[value.ID] = true
			count++
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if count != 211 || !seen["job-204"] || !seen["a"] || !seen["f"] {
		t.Fatal("job paging missed a retained source", count)
	}
	maximum := jobHTTPPage(t, jobHTTPGet(f, "/api/v1/ai/jobs?limit=100"))
	if len(maximum.Data) != 100 || maximum.NextCursor == nil {
		t.Fatal("maximum page did not contain 100 actual sources")
	}
}

func TestAIJobHTTPPreservesExactIdentityAndEncodedCursor(t *testing.T) {
	ids := []string{"e", "legacy/job\x00😀", strings.Repeat("😀", 128)}
	f := jobHTTPFixture(t, 0, false, ids[1:]...)
	cursor := ""
	for i, id := range ids {
		path := "/api/v1/ai/jobs?status=failed&limit=1"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page := jobHTTPPage(t, jobHTTPGet(f, path))
		if len(page.Data) != 1 || page.Data[0].ID != id || (page.NextCursor == nil) != (i == len(ids)-1) {
			t.Fatal("job HTTP continuation changed an exact identity", i, page)
		}
		if page.NextCursor != nil {
			cursor = *page.NextCursor
		}
	}
}

func TestAIJobHTTPAdmissionRejectsInvalidRequestsAndUnimplementedWrites(t *testing.T) {
	f := jobHTTPFixture(t, 0, false)
	path := "/api/v1/ai/jobs"
	expectError(t, respond(f.handler, domainRequest(http.MethodGet, path, "", nil, "", "", "")), 401, "AUTHENTICATION_REQUIRED")
	worker := domainRequest(http.MethodGet, path, "", nil, "", "", "")
	worker.Header.Set("Authorization", "Bearer worker-fixture-token")
	expectError(t, respond(f.handler, worker), 401, "AUTHENTICATION_REQUIRED")
	noOrigin := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	noOrigin.Header.Del("Origin")
	jobHTTPPage(t, respond(f.handler, noOrigin))
	crossSite := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	expectError(t, respond(f.handler, crossSite), 403, "ORIGIN_REJECTED")
	for _, origin := range []string{"", "https://foreign.test"} {
		r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		r.Header.Set("Origin", origin)
		expectError(t, respond(f.handler, r), 403, "ORIGIN_REJECTED")
	}
	for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		response := respond(f.handler, domainRequest(method, path, "", f.cookie, f.csrf, "job-http-method", `"1"`))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodGet {
			t.Fatal("job status route advertised an unimplemented write")
		}
	}
	// The separately contracted submission is not implemented by this reader.
	expectError(t, respond(f.handler, domainRequest(http.MethodPost, path, `{}`, f.cookie, f.csrf, "job-http-submit", "")), 404, "NOT_FOUND")
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = -1 },
		func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = 1 },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	} {
		r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		mutate(r)
		expectError(t, respond(f.handler, r), 400, "INVALID_BODY")
	}
	for _, query := range []string{
		"unknown=x", "status=", "status=unknown", "status=pending&status=failed", "status=%ff", "limit=0", "limit=101",
		"limit=1&limit=2", "limit=%", "limit=1;cursor=x", "cursor=", "cursor=a&cursor=b", "cursor=%ff",
		"cursor=" + strings.Repeat("x", 2049), strings.Repeat("x", (16<<10)+1),
	} {
		r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		r.URL.RawQuery = query
		expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
	}
	r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.URL.RawPath = "/api/v1/ai/%6aobs"
	expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.URL.RawQuery = "cursor=" + strings.Repeat("x", 2048)
	expectError(t, respond(f.handler, r), 400, "INVALID_CURSOR")
	r.URL.RawQuery = "limit=" + strings.Repeat("0", (16<<10)-len("limit=")-1) + "1"
	if page := jobHTTPPage(t, respond(f.handler, r)); len(page.Data) != 1 || page.NextCursor == nil {
		t.Fatal("exact query byte budget changed the job page")
	}
	r.URL.RawQuery += "0"
	expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
}

func TestAIJobHTTPWithholdsCorruptLookaheadAndBodyTimeRevocation(t *testing.T) {
	f := jobHTTPFixture(t, 0, true)
	response := jobHTTPGet(f, "/api/v1/ai/jobs?limit=1")
	expectError(t, response, 503, "SERVICE_UNAVAILABLE")
	if strings.Contains(response.Body.String(), `"id":"a"`) || strings.Contains(response.Body.String(), "invalid-private-time") {
		t.Fatal("corrupt lookahead exposed source or private error text")
	}
	r := domainRequest(http.MethodGet, "/api/v1/ai/jobs", "", f.cookie, f.csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "job-revoke-during-body"); err != nil {
			t.Fatal(err)
		}
	}})
	expectError(t, respond(f.handler, r), 401, "AUTHENTICATION_REQUIRED")
}

func TestAIJobHTTPReadsAfterBodyTimeOwnerDeletion(t *testing.T) {
	f := jobHTTPFixture(t, 0, false)
	catalog, err := store.NewCatalog(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	r := domainRequest(http.MethodGet, "/api/v1/ai/jobs?status=pending", "", f.cookie, f.csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := catalog.Delete(t.Context(), f.cookie.Value, "job-delete-owner-body", f.item, 1); err != nil {
			t.Fatal(err)
		}
	}})
	page := jobHTTPPage(t, respond(f.handler, r))
	if len(page.Data) != 0 || page.NextCursor != nil {
		t.Fatal("job read returned rows deleted before its transaction", page)
	}
}

func TestAIJobHTTPActualVerifiedTLSSocketKeepsStatusPrivate(t *testing.T) {
	f := jobHTTPFixture(t, 0, false)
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
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+aiJobListPath+"?status=leased", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(f.cookie)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	var page store.AIJobStatusPage
	if err != nil || response.StatusCode != http.StatusOK || response.TLS == nil || len(response.TLS.VerifiedChains) == 0 ||
		response.Header.Get("Strict-Transport-Security") == "" || response.Header.Get("Cache-Control") != "no-store" ||
		response.Header.Get("ETag") != "" || json.Unmarshal(body, &page) != nil || len(page.Data) != 1 || page.Data[0].ID != "b" ||
		strings.Contains(string(body), "PrivateErrorToken") || strings.Contains(string(body), "PrivateLeaseOwner") {
		t.Fatal("verified TLS job page lost its status or transport protections", err)
	}
}

func TestAIJobHTTPRequiresCompletedSession(t *testing.T) {
	auth := newTestAuth(t)
	setupAccount(t, auth, false)
	cookie, csrf := testCredentials(t, auth, initialPassword)
	request := domainRequest(http.MethodGet, "/api/v1/ai/jobs", "", cookie, csrf, "", "")
	expectError(t, respond(authHandler(t, auth), request), 403, "PASSWORD_CHANGE_REQUIRED")
}

func FuzzAIJobListQuery(f *testing.F) {
	for _, query := range []string{"", "status=pending&limit=1", "status=failed&cursor=opaque", "status=other", "status=pending&status=failed", "cursor=%ff", "limit=1;cursor=x"} {
		f.Add(query)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 20<<10 {
			t.Skip()
		}
		request := apiRequest(http.MethodGet, "/api/v1/ai/jobs", "")
		request.URL.RawQuery = raw
		response := httptest.NewRecorder()
		cursor, limit, status, ok := aiJobListQuery(response, request, "request")
		if !ok {
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"INVALID_QUERY"`) {
				t.Fatal("invalid job query returned an unsafe failure")
			}
			return
		}
		values, err := url.ParseQuery(raw)
		if err != nil || len(raw) > 16<<10 || limit < 1 || limit > 100 || len(cursor) > 2048 || !utf8.ValidString(cursor) ||
			values.Get("cursor") != cursor || values.Get("status") != status {
			t.Fatal("job query changed or exceeded its exact scope")
		}
		switch status {
		case "", "pending", "leased", "retry_wait", "completed", "failed", "cancelled":
		default:
			t.Fatal("job query accepted an undocumented status")
		}
		if value, present := values["limit"]; present {
			parsed, err := strconv.Atoi(value[0])
			if err != nil || parsed != limit {
				t.Fatal("job page limit changed")
			}
		} else if limit != 50 {
			t.Fatal("job default page limit changed")
		}
		for name, entries := range values {
			if (name != "status" && name != "limit" && name != "cursor") || len(entries) != 1 {
				t.Fatal("job query accepted an unknown or repeated field")
			}
		}
	})
}
