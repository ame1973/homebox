package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"homebox/internal/store"
)

func TestGlobalMediaDigestHTTPPagesExactClaimsAndKeepsCursorScopesSeparate(t *testing.T) {
	digest, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	ids := []string{"\x00Media\r\n", ".", "..", "a/b", "家😀", strings.Repeat("😀", 128)}
	for index := 0; index < 105; index++ {
		ids = append(ids, fmt.Sprintf("digest-%03d", index))
	}
	ids = append(ids, "different-digest")
	f := newMediaHTTPFixtureWithDigests(t, ids, map[string]string{"different-digest": other, "empty-media": other, "links": other})
	wanted := append([]string{"photo"}, ids[:len(ids)-1]...)
	sort.Strings(wanted)
	cursor, count := "", 0
	for {
		values := url.Values{"sha256": {digest}}
		if cursor != "" {
			values.Set("cursor", cursor)
		}
		started := time.Now().UTC()
		response := mediaHTTPGet(f, "/api/v1/media?"+values.Encode())
		if response.Code != http.StatusOK {
			t.Fatalf("media digest page status %d; %s", response.Code, f.diagnoseSession(f.cookie.Value, started))
		}
		page := globalMediaHTTPPage(t, response)
		if len(page.Data) == 0 || len(page.Data) > 50 || count == 0 && len(page.Data) != 50 {
			t.Fatal("invalid digest-claim page size", len(page.Data))
		}
		for _, image := range page.Data {
			if count >= len(wanted) || image.ID != wanted[count] || image.SHA256 != digest || image.Verification != "unverified" {
				t.Fatal("filtered source changed identity, order or digest", count, image)
			}
			count++
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if count != len(wanted) {
		t.Fatal("filtered pages omitted source claims", count, len(wanted))
	}
	first := globalMediaHTTPPage(t, mediaHTTPGet(f, "/api/v1/media?sha256="+digest+"&limit=1"))
	if len(first.Data) != 1 || first.Data[0].ID != "\x00Media\r\n" || first.NextCursor == nil {
		t.Fatal("wrong exact first source")
	}
	second := globalMediaHTTPPage(t, mediaHTTPGet(f, "/api/v1/media?sha256="+digest+"&limit=1&cursor="+url.QueryEscape(*first.NextCursor)))
	if len(second.Data) != 1 || second.Data[0].ID != "." {
		t.Fatal("exact cursor did not retain the next source")
	}
	global := globalMediaHTTPPage(t, mediaHTTPGet(f, "/api/v1/media?limit=1"))
	if global.NextCursor == nil {
		t.Fatal("missing global cursor")
	}
	for _, path := range []string{
		"/api/v1/media?sha256=" + other + "&limit=1&cursor=" + url.QueryEscape(*first.NextCursor),
		"/api/v1/media?limit=1&cursor=" + url.QueryEscape(*first.NextCursor),
		"/api/v1/media?sha256=" + digest + "&limit=1&cursor=" + url.QueryEscape(*global.NextCursor),
		"/api/v1/media?sha256=" + digest + "&limit=2&cursor=" + url.QueryEscape(*first.NextCursor),
	} {
		expectError(t, mediaHTTPGet(f, path), 400, "INVALID_CURSOR")
	}
	remaining := globalMediaHTTPPage(t, mediaHTTPGet(f, "/api/v1/media?sha256="+other+"&limit=10"))
	if len(remaining.Data) != 3 || remaining.NextCursor != nil {
		t.Fatal("filter did not retain the distinct digest scope")
	}
	missing := globalMediaHTTPPage(t, mediaHTTPGet(f, "/api/v1/media?sha256="+strings.Repeat("c", 64)))
	if len(missing.Data) != 0 || missing.NextCursor != nil {
		t.Fatal("missing digest did not return an empty actual page")
	}
	if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "digest-http-fresh-login"); err != nil {
		t.Fatal(err)
	}
	f.cookie, f.csrf = testCredentials(t, f.auth, changedPassword, f.diagnoseSession)
	again := globalMediaHTTPPage(t, mediaHTTPGet(f, "/api/v1/media?sha256="+digest+"&limit=1&cursor="+url.QueryEscape(*first.NextCursor)))
	if len(again.Data) != 1 || again.Data[0].ID != "." {
		t.Fatal("fresh same-principal session could not continue")
	}
}

func TestGlobalMediaDigestHTTPStrictQueryAndAuthorization(t *testing.T) {
	f := newMediaHTTPFixture(t)
	digest := strings.Repeat("a", 64)
	for _, raw := range []string{
		"sha256=", "sha256=" + strings.Repeat("A", 64), "sha256=" + strings.Repeat("g", 64), "sha256=" + digest + "%0A",
		"sha256=" + digest[:63], "sha256=" + digest + "&sha256=" + digest, "sha256=%FF", "sha256=%",
		"sha256=" + digest + "&unknown=x", "sha256=" + digest + "&limit=1&limit=2", "sha256=" + digest + "&cursor=", "sha256=" + digest + "&cursor=%FF",
	} {
		r := domainRequest(http.MethodGet, "/api/v1/media", "", f.cookie, f.csrf, "", "")
		r.URL.RawQuery = raw
		expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
	}
	raw := "sha256=" + digest + "&limit=" + strings.Repeat("0", (16<<10)-len("sha256=")-len(digest)-len("&limit=")-1) + "1"
	r := domainRequest(http.MethodGet, "/api/v1/media", "", f.cookie, f.csrf, "", "")
	r.URL.RawQuery = raw
	page := globalMediaHTTPPage(t, respond(f.handler, r))
	if len(page.Data) != 1 || page.NextCursor == nil {
		t.Fatal("exact query-byte budget rejected the digest scope")
	}
	r = domainRequest(http.MethodGet, "/api/v1/media", "", f.cookie, f.csrf, "", "")
	r.URL.RawQuery = raw + "0"
	expectError(t, respond(f.handler, r), 400, "INVALID_QUERY")
	path := "/api/v1/media?sha256=" + digest
	expectError(t, respond(f.handler, domainRequest(http.MethodGet, path, "", nil, "", "", "")), 401, "AUTHENTICATION_REQUIRED")
	r = domainRequest(http.MethodGet, path, "", nil, "", "", "")
	r.Header.Set("Authorization", "Bearer not-an-admin-session")
	expectError(t, respond(f.handler, r), 401, "AUTHENTICATION_REQUIRED")
	incomplete := newTestAuth(t)
	setupAccount(t, incomplete, false)
	cookie, csrf := testCredentials(t, incomplete, initialPassword)
	expectError(t, respond(authHandler(t, incomplete), domainRequest(http.MethodGet, path, "", cookie, csrf, "", "")), 403, "PASSWORD_CHANGE_REQUIRED")
	for _, origin := range []string{"", "https://foreign.test"} {
		r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		r.Header.Set("Origin", origin)
		expectError(t, respond(f.handler, r), 403, "ORIGIN_REJECTED")
	}
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	expectError(t, respond(f.handler, r), 403, "ORIGIN_REJECTED")
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = -1 },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	} {
		r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		mutate(r)
		expectError(t, respond(f.handler, r), 400, "INVALID_BODY")
	}
	for _, path := range []string{
		"/api/v1/media/links?owner_type=item&owner_id=" + url.QueryEscape(f.owner.ID) + "&sha256=" + digest,
		"/api/v1/media/photo/links?sha256=" + digest,
	} {
		expectError(t, mediaHTTPGet(f, path), 400, "INVALID_QUERY")
	}
}

func TestGlobalMediaDigestHTTPReadsFreshSourceAndSessionAfterBody(t *testing.T) {
	f := newMediaHTTPFixture(t)
	library, err := store.NewMediaLibrary(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/media?sha256=" + strings.Repeat("a", 64)
	r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		started := time.Now().UTC()
		_, err := library.Attach(t.Context(), f.cookie.Value, "digest-http-body-attach", "photo", 7,
			store.MediaLinkCreate{ItemID: &f.empty.ID, OwnerRevision: f.empty.Revision})
		if errors.Is(err, store.ErrAuthentication) {
			t.Fatalf("actual source change rejected session; %s", f.diagnoseSession(f.cookie.Value, started))
		}
		if err != nil {
			t.Fatal("actual source change during body read:", err)
		}
	}})
	page := globalMediaHTTPPage(t, respond(f.handler, r))
	var found bool
	for _, image := range page.Data {
		if image.ID == "photo" {
			found = image.Revision == 8
		}
	}
	if !found {
		t.Fatal("filtered read returned source from before body completion")
	}
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "digest-http-body-logout"); err != nil {
			t.Fatal(err)
		}
	}})
	expectError(t, respond(f.handler, r), 401, "AUTHENTICATION_REQUIRED")
}

func TestGlobalMediaDigestHTTPWithholdsCorruptLookahead(t *testing.T) {
	f := newMediaHTTPFixtureWithOverrides(t, nil, nil, map[string]bool{"photo": true})
	digest := strings.Repeat("a", 64)
	for _, limit := range []string{"2", "3"} {
		response := mediaHTTPGet(f, "/api/v1/media?sha256="+digest+"&limit="+limit)
		expectError(t, response, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE")
		if strings.Contains(response.Body.String(), "empty-media") || strings.Contains(response.Body.String(), "private-storage") || response.Header().Get("ETag") != "" {
			t.Fatal("invalid filtered source exposed a prefix or private data")
		}
	}
}

func TestGlobalMediaDigestHTTPThroughVerifiedTLS(t *testing.T) {
	f := newMediaHTTPFixture(t)
	server := httptest.NewTLSServer(f.handler)
	defer server.Close()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/media?sha256="+strings.Repeat("a", 64), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = "homebox.test"
	r.Header.Set("Origin", "https://homebox.test")
	r.AddCookie(f.cookie)
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var page store.MediaList
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&page) != nil || len(page.Data) != 3 ||
		response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("ETag") != "" || response.Header.Get("Strict-Transport-Security") == "" {
		t.Fatal("verified TLS digest discovery failed", response.StatusCode)
	}
}

func TestGlobalMediaDigestHTTPContractResponses(t *testing.T) {
	digest := strings.Repeat("a", 64)
	f := newMediaHTTPFixtureWithDigests(t, nil, map[string]string{"links": strings.Repeat("b", 64)})
	response := mediaHTTPGet(f, "/api/v1/media?sha256="+digest)
	page := globalMediaHTTPPage(t, response)
	if len(page.Data) != 2 || page.Data[0].ID != "empty-media" || page.Data[1].ID != "photo" {
		t.Fatal("wrong synthetic digest source")
	}
	t.Logf("MEDIA_DIGEST_HTTP_CONTRACT %s", response.Body.String())
	emptyResponse := mediaHTTPGet(f, "/api/v1/media?sha256="+strings.Repeat("c", 64))
	empty := globalMediaHTTPPage(t, emptyResponse)
	if len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("wrong empty digest source")
	}
	t.Logf("MEDIA_DIGEST_HTTP_EMPTY_CONTRACT %s", emptyResponse.Body.String())
}
