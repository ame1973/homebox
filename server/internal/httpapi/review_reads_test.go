package httpapi

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"homebox/internal/password"
	"homebox/internal/store"
)

type reviewHTTPFixture struct {
	auth         *store.Auth
	handler      http.Handler
	cookie       *http.Cookie
	csrf         string
	item         string
	other        string
	diagnoseRead func(time.Time, int) string
}

// Seed retained candidate claims only while Store is closed; no image files are opened.
func newReviewHTTPFixture(t *testing.T, corruptLookahead bool, extra ...int) reviewHTTPFixture {
	return newReviewHTTPFixtureWithIDs(t, corruptLookahead, nil, extra...)
}

func newReviewHTTPFixtureWithIDs(t *testing.T, corruptLookahead bool, ids []string, extra ...int) reviewHTTPFixture {
	return newReviewHTTPFixtureWithSeed(t, corruptLookahead, ids, nil, extra...)
}

func newReviewHTTPFixtureWithSeed(t *testing.T, corruptLookahead bool, ids []string, seed func(*sql.Tx, string) error, extra ...int) reviewHTTPFixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "review.sqlite")
	db, err := store.Open(t.Context(), store.Config{Path: path, Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if db != nil {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	auth, err := db.NewAuth(store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
	if err != nil {
		t.Fatal(err)
	}
	setupAccount(t, auth, true)
	cookie, _ := testCredentials(t, auth, changedPassword)
	catalog, err := store.NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	reportCreateFailure := func(stage string, started time.Time, cause error) {
		t.Helper()
		ended := time.Now().UTC()
		if closeErr := db.Close(); closeErr != nil {
			t.Fatalf("%s: %v; close fixture for diagnosis: %v", stage, cause, closeErr)
		}
		db = nil
		inspection, openErr := sql.Open("sqlite", path)
		if openErr != nil {
			t.Fatalf("%s: %v; open fixture for diagnosis: %v", stage, cause, openErr)
		}
		defer inspection.Close()
		var created, seen, expires string
		if queryErr := inspection.QueryRowContext(t.Context(), `SELECT created_at,last_seen_at,expires_at FROM sessions
 WHERE revoked_at IS NULL ORDER BY created_at DESC LIMIT 1`).Scan(&created, &seen, &expires); queryErr != nil {
			t.Fatalf("%s: %v; read fixture session for diagnosis: %v", stage, cause, queryErr)
		}
		creation, firstErr := time.Parse(time.RFC3339Nano, created)
		activity, secondErr := time.Parse(time.RFC3339Nano, seen)
		expiry, thirdErr := time.Parse(time.RFC3339Nano, expires)
		if firstErr != nil || secondErr != nil || thirdErr != nil {
			t.Fatalf("%s: %v; fixture session timestamps are invalid", stage, cause)
		}
		t.Fatalf("%s: %v; clock comparisons: end_before_start=%t start_before_creation=%t start_before_activity=%t end_before_activity=%t start_at_or_after_expiry=%t end_at_or_after_expiry=%t",
			stage, cause, ended.Before(started), started.Before(creation), started.Before(activity), ended.Before(activity), !started.Before(expiry), !ended.Before(expiry))
	}
	started := time.Now().UTC()
	first, err := catalog.Create(t.Context(), cookie.Value, "review-http-first", store.ItemCreate{Name: "Review Item"})
	if err != nil {
		reportCreateFailure("create first review Item", started, err)
	}
	started = time.Now().UTC()
	second, err := catalog.Create(t.Context(), cookie.Value, "review-http-second", store.ItemCreate{Name: "Other Item"})
	if err != nil {
		reportCreateFailure("create second review Item", started, err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db = nil
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if _, err = raw.ExecContext(t.Context(), "PRAGMA foreign_keys=ON"); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	tx, err := raw.BeginTx(t.Context(), nil)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	values := []struct{ id, owner, field, raw, state string }{
		{"a", first.ID, "keyword", "PrivatePendingOCR", "needs_review"},
		{"b", first.ID, "specification", "SupersededPrivateRaw", "corrected"},
		{"c", second.ID, "keyword", "PrivateRejectedOCR", "rejected"},
	}
	for _, id := range ids {
		values = append(values, struct{ id, owner, field, raw, state string }{id, second.ID, "keyword", "Exact retained candidate", "needs_review"})
	}
	if len(extra) > 1 && extra[1] > 0 {
		values = append(values,
			struct{ id, owner, field, raw, state string }{"title", second.ID, "title", "PrivateTitle", "needs_review"},
			struct{ id, owner, field, raw, state string }{"category", second.ID, "category", "PrivateCategory", "needs_review"},
			struct{ id, owner, field, raw, state string }{"tag", second.ID, "tag", "PrivateTag", "needs_review"},
		)
	}
	for _, value := range values {
		var corrected, reviewed any
		if value.state == "corrected" {
			corrected = "ApprovedCorrection"
		}
		if value.state != "needs_review" {
			reviewed = "2026-11-27T00:00:00Z"
		}
		if _, err = tx.ExecContext(t.Context(), `INSERT INTO ai_review_entries(id,item_id,field_key,raw_value,corrected_value,state,reviewed_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,'2026','2026')`, value.id, value.owner, value.field, value.raw, corrected, value.state, reviewed); err != nil {
			tx.Rollback()
			raw.Close()
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(t.Context(), "INSERT INTO projection_revisions VALUES('ai_review',?,1)", value.id); err != nil {
			tx.Rollback()
			raw.Close()
			t.Fatal(err)
		}
	}
	if len(extra) > 0 {
		for index := 0; index < extra[0]; index++ {
			id := fmt.Sprintf("extra-%03d", index)
			if _, err = tx.ExecContext(t.Context(), `INSERT INTO ai_review_entries(id,item_id,field_key,raw_value,state,created_at,updated_at)
 VALUES(?,?,'keyword','Private extra','needs_review','2026','2026')`, id, first.ID); err != nil {
				tx.Rollback()
				raw.Close()
				t.Fatal(err)
			}
			if _, err = tx.ExecContext(t.Context(), "INSERT INTO projection_revisions VALUES('ai_review',?,1)", id); err != nil {
				tx.Rollback()
				raw.Close()
				t.Fatal(err)
			}
		}
	}
	if corruptLookahead {
		if _, err = tx.ExecContext(t.Context(), "UPDATE ai_review_entries SET raw_value=CAST(X'ff' AS TEXT) WHERE id='b'"); err != nil {
			tx.Rollback()
			raw.Close()
			t.Fatal(err)
		}
	}
	if seed != nil {
		if err = seed(tx, first.ID); err != nil {
			tx.Rollback()
			raw.Close()
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), store.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	auth, err = db.NewAuth(store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
	if err != nil {
		t.Fatal(err)
	}
	cookie, csrf := testCredentials(t, auth, changedPassword)
	diagnoseRead := func(started time.Time, status int) string {
		t.Helper()
		ended := time.Now().UTC()
		if closeErr := db.Close(); closeErr != nil {
			return fmt.Sprintf("review page status %d; fixture close failed", status)
		}
		db = nil
		inspection, openErr := sql.Open("sqlite", path)
		if openErr != nil {
			return fmt.Sprintf("review page status %d; fixture inspection failed", status)
		}
		defer inspection.Close()
		var created, seen, expires string
		var revoked, epochMatches bool
		digest := sha256.Sum256([]byte(cookie.Value))
		if queryErr := inspection.QueryRowContext(t.Context(), `SELECT created_at,last_seen_at,expires_at,revoked_at IS NOT NULL,
 dataset_epoch=(SELECT dataset_epoch FROM sync_state WHERE singleton=1) FROM sessions WHERE token_hash=?`, hex.EncodeToString(digest[:])).
			Scan(&created, &seen, &expires, &revoked, &epochMatches); queryErr != nil {
			return fmt.Sprintf("review page status %d; fixture session inspection failed", status)
		}
		creation, firstErr := time.Parse(time.RFC3339Nano, created)
		activity, secondErr := time.Parse(time.RFC3339Nano, seen)
		expiry, thirdErr := time.Parse(time.RFC3339Nano, expires)
		if firstErr != nil || secondErr != nil || thirdErr != nil {
			return fmt.Sprintf("review page status %d; fixture session timestamps are invalid", status)
		}
		return fmt.Sprintf("review page status %d; clock comparisons: end_before_start=%t start_before_creation=%t start_before_activity=%t end_before_activity=%t start_at_or_after_expiry=%t end_at_or_after_expiry=%t revoked=%t epoch_matches=%t",
			status, ended.Before(started), started.Before(creation), started.Before(activity), ended.Before(activity), !started.Before(expiry), !ended.Before(expiry), revoked, epochMatches)
	}
	return reviewHTTPFixture{auth: auth, handler: authHandler(t, auth), cookie: cookie, csrf: csrf, item: first.ID, other: second.ID, diagnoseRead: diagnoseRead}
}

func reviewHTTPGet(f reviewHTTPFixture, path string) *httptest.ResponseRecorder {
	return respond(f.handler, domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", ""))
}

func reviewHTTPPage(t *testing.T, response *httptest.ResponseRecorder) store.ReviewList {
	t.Helper()
	var page store.ReviewList
	var fields map[string]json.RawMessage
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil || json.Unmarshal(response.Body.Bytes(), &fields) != nil ||
		len(fields) != 2 || fields["next_cursor"] == nil || page.Data == nil || response.Header().Get("ETag") != "" ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("invalid review HTTP page: status %d", response.Code)
	}
	return page
}

func TestReviewHTTPPagesExposeAuthorizedSourceAndScopedContinuations(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	base := "/api/v1/ai/reviews?item_id=" + url.QueryEscape(f.item) + "&limit=1"
	firstResponse := reviewHTTPGet(f, base)
	t.Logf("REVIEW_HTTP_CONTRACT %s", strings.TrimSpace(firstResponse.Body.String()))
	first := reviewHTTPPage(t, firstResponse)
	if len(first.Data) != 1 || first.Data[0].ID != "a" || first.Data[0].RawValue != "PrivatePendingOCR" ||
		first.Data[0].EffectiveValue != nil || first.NextCursor == nil {
		t.Fatal("pending review source or continuation was lost", first)
	}
	lastResponse := reviewHTTPGet(f, base+"&cursor="+url.QueryEscape(*first.NextCursor))
	t.Logf("REVIEW_HTTP_CONTRACT %s", strings.TrimSpace(lastResponse.Body.String()))
	last := reviewHTTPPage(t, lastResponse)
	if len(last.Data) != 1 || last.Data[0].ID != "b" || last.Data[0].RawValue != "SupersededPrivateRaw" ||
		last.Data[0].EffectiveValue == nil || *last.Data[0].EffectiveValue != "ApprovedCorrection" || last.NextCursor != nil {
		t.Fatal("corrected review source was not preserved", last)
	}
	filteredResponse := reviewHTTPGet(f, "/api/v1/ai/reviews?state=rejected&item_id="+url.QueryEscape(f.other))
	t.Logf("REVIEW_HTTP_CONTRACT %s", strings.TrimSpace(filteredResponse.Body.String()))
	filtered := reviewHTTPPage(t, filteredResponse)
	if len(filtered.Data) != 1 || filtered.Data[0].ID != "c" || filtered.Data[0].EffectiveValue != nil || filtered.NextCursor != nil {
		t.Fatal("state and owner filters changed the rejected source", filtered)
	}
	for _, path := range []string{
		"/api/v1/ai/reviews?item_id=" + url.QueryEscape(f.other) + "&limit=1&cursor=" + url.QueryEscape(*first.NextCursor),
		"/api/v1/ai/reviews?item_id=" + url.QueryEscape(f.item) + "&limit=2&cursor=" + url.QueryEscape(*first.NextCursor),
		base + "&state=needs_review&cursor=" + url.QueryEscape(*first.NextCursor),
		base + "&cursor=" + url.QueryEscape(*first.NextCursor+"x"),
	} {
		expectError(t, reviewHTTPGet(f, path), http.StatusBadRequest, "INVALID_CURSOR")
	}
}

func TestReviewHTTPReadFailureDiagnosticIsMetadataOnly(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	value := f.diagnoseRead(time.Now().UTC().Add(time.Minute), http.StatusUnauthorized)
	for _, expected := range []string{"status 401", "end_before_start=true", "revoked=false", "epoch_matches=true"} {
		if !strings.Contains(value, expected) {
			t.Fatal("read diagnostic omitted a safe fixture relationship")
		}
	}
	digest := sha256.Sum256([]byte(f.cookie.Value))
	for _, private := range []string{f.cookie.Value, hex.EncodeToString(digest[:]), f.item, f.other, changedPassword, "PrivatePendingOCR"} {
		if strings.Contains(value, private) {
			t.Fatal("read diagnostic exposed a fixture credential or source")
		}
	}
}

func TestReviewHTTPDefaultPagesCompleteRetainedCandidates(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 205)
	cursor, count := "", 0
	seen := make(map[string]bool)
	for {
		path := reviewListPath
		if cursor != "" {
			path += "?cursor=" + url.QueryEscape(cursor)
		}
		started := time.Now().UTC()
		response := reviewHTTPGet(f, path)
		if response.Code != http.StatusOK {
			t.Fatal(f.diagnoseRead(started, response.Code))
		}
		page := reviewHTTPPage(t, response)
		if len(page.Data) == 0 || len(page.Data) > 50 || count == 0 && len(page.Data) != 50 {
			t.Fatal("review page did not apply its default limit", len(page.Data))
		}
		for _, value := range page.Data {
			if seen[value.ID] {
				t.Fatal("review continuation repeated an identity", value.ID)
			}
			seen[value.ID] = true
			count++
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if count != 208 || !seen["extra-204"] || !seen["a"] || !seen["b"] || !seen["c"] {
		t.Fatal("review pages did not traverse every retained candidate", count)
	}
	maximum := reviewHTTPPage(t, reviewHTTPGet(f, reviewListPath+"?limit=100"))
	if len(maximum.Data) != 100 || maximum.NextCursor == nil {
		t.Fatal("review maximum page did not return 100 actual sources")
	}
}

func TestReviewHTTPAdmissionRejectsBodiesInvalidQueriesAndUnimplementedWrites(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	path := "/api/v1/ai/reviews"
	expectError(t, respond(f.handler, domainRequest(http.MethodGet, path, "", nil, "", "", "")), 401, "AUTHENTICATION_REQUIRED")
	for _, origin := range []string{"", "https://foreign.test"} {
		r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		r.Header.Set("Origin", origin)
		expectError(t, respond(f.handler, r), 403, "ORIGIN_REJECTED")
	}
	for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPatch, http.MethodDelete} {
		response := respond(f.handler, domainRequest(method, path, "", f.cookie, f.csrf, "review-http-method", `"1"`))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodGet {
			t.Fatal("review list advertised an unimplemented write")
		}
	}
	expectError(t, respond(f.handler, domainRequest(http.MethodPatch, path+"/a", `{"action":"accept"}`, f.cookie, f.csrf, "review-missing-item-proof", `"1"`)), 422, "VALIDATION_ERROR")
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
		"unknown=x", "state=", "state=other", "state=accepted&state=rejected", "item_id=", "item_id=" + strings.Repeat("x", 129),
		"item_id=a&item_id=b", "limit=0", "limit=101", "limit=1&limit=2", "limit=%", "limit=1;cursor=x",
		"cursor=", "cursor=a&cursor=b", "cursor=%ff", "cursor=" + strings.Repeat("x", 2049), "item_id=%ff", strings.Repeat("x", (16<<10)+1),
	} {
		r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		r.URL.RawQuery = query
		expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
	}
	r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.URL.RawPath = "/api/v1/ai/%72eviews"
	expectError(t, respond(f.handler, r), 400, "INVALID_REVIEW_URL")
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.URL.RawQuery = "cursor=" + strings.Repeat("x", 2048)
	expectError(t, respond(f.handler, r), 400, "INVALID_CURSOR")
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.URL.RawQuery = "limit=" + strings.Repeat("0", (16<<10)-len("limit=")-1) + "1"
	if page := reviewHTTPPage(t, respond(f.handler, r)); len(page.Data) != 1 || page.NextCursor == nil {
		t.Fatal("exact query byte budget changed the selected page")
	}
	r.URL.RawQuery += "0"
	expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
}

func TestReviewHTTPActualVerifiedTLSSocketKeepsSourcePrivate(t *testing.T) {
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
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+reviewListPath+"?limit=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", origin)
	request.AddCookie(f.cookie)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	var page store.ReviewList
	if err != nil || response.StatusCode != http.StatusOK || response.TLS == nil || len(response.TLS.VerifiedChains) == 0 ||
		response.Header.Get("Strict-Transport-Security") == "" || response.Header.Get("Cache-Control") != "no-store" ||
		response.Header.Get("ETag") != "" || json.Unmarshal(body, &page) != nil || len(page.Data) != 1 ||
		page.Data[0].RawValue != "PrivatePendingOCR" || page.Data[0].EffectiveValue != nil {
		t.Fatal("verified TLS review page lost its private source or transport protections", err)
	}
}

func FuzzReviewListQuery(f *testing.F) {
	for _, query := range []string{"", "state=needs_review&limit=1", "item_id=%00%E5%AE%B6", "item_id=%ff", "state=other",
		"state=accepted&state=rejected", "cursor=%ff", "limit=1;cursor=x", "limit=100&cursor=opaque"} {
		f.Add(query)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 20<<10 {
			t.Skip()
		}
		request := apiRequest(http.MethodGet, reviewListPath, "")
		request.URL.RawQuery = raw
		response := httptest.NewRecorder()
		cursor, limit, filters, ok := reviewListQuery(response, request, "request")
		if !ok {
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"INVALID_QUERY"`) {
				t.Fatal("invalid review query returned an unsafe failure")
			}
			return
		}
		values, err := url.ParseQuery(raw)
		if err != nil || len(raw) > 16<<10 || limit < 1 || limit > 100 || len(cursor) > 2048 || !utf8.ValidString(cursor) ||
			values.Get("cursor") != cursor || values.Get("item_id") != filters.ItemID || values.Get("state") != filters.State ||
			filters.ItemID != "" && (!utf8.ValidString(filters.ItemID) || utf8.RuneCountInString(filters.ItemID) > 128) {
			t.Fatal("review query changed or exceeded its exact scope")
		}
		switch filters.State {
		case "", "needs_review", "accepted", "corrected", "rejected":
		default:
			t.Fatal("review query accepted an undocumented state")
		}
		if value, present := values["limit"]; present {
			parsed, err := strconv.Atoi(value[0])
			if err != nil || parsed != limit {
				t.Fatal("review page limit changed")
			}
		} else if limit != 50 {
			t.Fatal("review default page limit changed")
		}
		for name, entries := range values {
			if (name != "state" && name != "item_id" && name != "limit" && name != "cursor") || len(entries) != 1 {
				t.Fatal("review query accepted an unknown or repeated field")
			}
		}
	})
}

func TestReviewHTTPWithholdsCorruptLookaheadAndRevokedSession(t *testing.T) {
	f := newReviewHTTPFixture(t, true)
	response := reviewHTTPGet(f, "/api/v1/ai/reviews?limit=1")
	expectError(t, response, 503, "SERVICE_UNAVAILABLE")
	if strings.Contains(response.Body.String(), "PrivatePendingOCR") {
		t.Fatal("corrupt lookahead leaked a private prefix")
	}
	r := domainRequest(http.MethodGet, "/api/v1/ai/reviews", "", f.cookie, f.csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "review-revoke-during-body"); err != nil {
			t.Fatal(err)
		}
	}})
	response = respond(f.handler, r)
	expectError(t, response, 401, "AUTHENTICATION_REQUIRED")
	if strings.Contains(response.Body.String(), "PrivatePendingOCR") {
		t.Fatal("revoked session received a private candidate")
	}
}
