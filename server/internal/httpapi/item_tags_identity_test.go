package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"homebox/internal/password"
	"homebox/internal/store"
)

type itemTagsIdentityFixture struct {
	auth       *store.Auth
	handler    http.Handler
	cookie     *http.Cookie
	csrf       string
	identities []string
}

// Seed retained identities only while the serving Store is closed. No Media files are opened.
func newItemTagsIdentityFixture(t *testing.T) itemTagsIdentityFixture {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "item-tags.sqlite")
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
	config := store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}}
	auth, err := db.NewAuth(config)
	if err != nil {
		t.Fatal(err)
	}
	setupAccount(t, auth, true)
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db = nil
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if _, err = raw.ExecContext(t.Context(), "PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	tx, err := raw.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	fixture := itemTagsIdentityFixture{identities: []string{"plain", "other", "legacy/item\x00😀", "\x00", ".", "..", "new", "tree", `back\slash`, "literal%2F", "name+plus", "semi;colon", "quote'group", "star*value", "paren(value)", "space here", strings.Repeat("界", 128)}}
	for i := range 52 {
		id := fmt.Sprintf("tag-%03d", i)
		exec("INSERT INTO tags(id,name) VALUES(?,?)", id, fmt.Sprintf("Exact tag %03d", i))
		exec("INSERT INTO projection_revisions VALUES('tag',?,3)", id)
	}
	for _, id := range append(fixture.identities, "corrupt/item") {
		exec(`INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES(?,'Retained owner','individual','legacy','legacy')`, id)
		exec("INSERT INTO projection_revisions VALUES('item',?,7)", id)
		count := 2
		if id == fixture.identities[2] {
			count = 52
		}
		for i := range count {
			tagID := fmt.Sprintf("tag-%03d", i)
			exec("INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", id, tagID)
			if id != "corrupt/item" || i != 1 {
				exec("INSERT INTO projection_revisions VALUES('item_tag',json_array(?,?),2)", id, tagID)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), store.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	fixture.auth, err = db.NewAuth(config)
	if err != nil {
		t.Fatal(err)
	}
	fixture.cookie, fixture.csrf = testCredentials(t, fixture.auth, changedPassword)
	fixture.handler = authHandler(t, fixture.auth)
	return fixture
}

func TestItemTagsIdentityHTTPReadsExactOwnersAndInterchangesCursors(t *testing.T) {
	f := newItemTagsIdentityFixture(t)
	read := func(path string) store.ItemTagList {
		t.Helper()
		response := respond(f.handler, domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", ""))
		ownedPageReply(t, response)
		var page store.ItemTagList
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	for _, id := range f.identities {
		alias := "/api/v1/item-tags-by-identity?id=" + url.QueryEscape(id)
		first := read(alias + "&limit=1")
		if len(first.Data) != 1 || first.Data[0].ID != "tag-000" || first.Data[0].Name != "Exact tag 000" || first.Data[0].Revision != 3 || first.NextCursor == nil {
			t.Fatalf("exact owner %q did not return its actual first membership", id)
		}
		second := read(alias + "&limit=1&cursor=" + url.QueryEscape(*first.NextCursor))
		if len(second.Data) != 1 || second.Data[0].ID != "tag-001" {
			t.Fatalf("exact owner %q did not continue its actual membership", id)
		}
	}
	path := "/api/v1/items/plain/tags?limit=1"
	alias := "/api/v1/item-tags-by-identity?id=plain&limit=1"
	firstPath, firstAlias := read(path), read(alias)
	if !reflect.DeepEqual(firstPath.Data, firstAlias.Data) || firstPath.NextCursor == nil || firstAlias.NextCursor == nil {
		t.Fatal("path and identity routes returned different first pages")
	}
	lastAlias := read(alias + "&cursor=" + url.QueryEscape(*firstPath.NextCursor))
	lastPath := read(path + "&cursor=" + url.QueryEscape(*firstAlias.NextCursor))
	if !reflect.DeepEqual(lastAlias.Data, lastPath.Data) || len(lastAlias.Data) != 1 || lastAlias.NextCursor != nil || lastPath.NextCursor != nil {
		t.Fatal("path and identity continuations did not interoperate")
	}
	f.cookie, f.csrf = testCredentials(t, f.auth, changedPassword)
	fresh := read(alias + "&cursor=" + url.QueryEscape(*firstPath.NextCursor))
	if !reflect.DeepEqual(fresh.Data, lastAlias.Data) || fresh.NextCursor != nil {
		t.Fatal("a fresh same-principal session could not continue the original scope")
	}
	for _, target := range []string{
		"/api/v1/item-tags-by-identity?id=other&limit=1&cursor=" + url.QueryEscape(*firstPath.NextCursor),
		"/api/v1/item-tags-by-identity?id=plain&limit=2&cursor=" + url.QueryEscape(*firstPath.NextCursor),
		"/api/v1/items/plain/aliases?limit=1&cursor=" + url.QueryEscape(*firstPath.NextCursor),
	} {
		expectError(t, respond(f.handler, domainRequest(http.MethodGet, target, "", f.cookie, f.csrf, "", "")), 400, "INVALID_CURSOR")
	}
	large := "/api/v1/item-tags-by-identity?id=" + url.QueryEscape(f.identities[2])
	first := read(large)
	if len(first.Data) != 50 || first.NextCursor == nil {
		t.Fatal("identity route changed the default page size")
	}
	last := read(large + "&cursor=" + url.QueryEscape(*first.NextCursor))
	if len(last.Data) != 2 || last.NextCursor != nil {
		t.Fatal("identity route lost retained memberships")
	}
	expectError(t, respond(f.handler, domainRequest(http.MethodGet, "/api/v1/item-tags-by-identity?id=missing", "", f.cookie, f.csrf, "", "")), 404, "NOT_FOUND")
	corrupt := respond(f.handler, domainRequest(http.MethodGet, "/api/v1/item-tags-by-identity?id=corrupt%2Fitem&limit=1", "", f.cookie, f.csrf, "", ""))
	expectError(t, corrupt, 503, "SERVICE_UNAVAILABLE")
	if strings.Contains(corrupt.Body.String(), "Exact tag") || corrupt.Header().Get("ETag") != "" {
		t.Fatal("corrupt membership returned a partial source or proof")
	}
}

func TestItemTagsIdentityHTTPReadsCurrentMembershipAfterBody(t *testing.T) {
	auth, handler, cookie, csrf := domainHTTPFixture(t)
	catalog, err := store.NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Create(t.Context(), cookie.Value, "item-tags-identity-create", store.ItemCreate{Name: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	taxonomy, err := store.NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := taxonomy.CreateTag(t.Context(), cookie.Value, "item-tags-identity-create-tag", "Original Tag")
	if err != nil {
		t.Fatal(err)
	}
	item, err = catalog.ReplaceTags(t.Context(), cookie.Value, "item-tags-identity-assign", item.ID, item.Revision, []string{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	r := domainRequest(http.MethodGet, "/api/v1/item-tags-by-identity?id="+url.QueryEscape(item.ID), "", cookie, csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := catalog.ReplaceTags(t.Context(), cookie.Value, "item-tags-identity-clear", item.ID, item.Revision, []string{}); err != nil {
			t.Fatal(err)
		}
	}})
	page := ownedPageReply(t, respond(handler, r))
	if len(page.Data) != 0 || page.NextCursor != nil {
		t.Fatal("the identity route returned stale membership after body reading")
	}
}

func FuzzItemTagsIdentityQuery(f *testing.F) {
	for _, query := range []string{"id=plain", "id=legacy%2F%00%E5%AE%B6&limit=1&cursor=opaque", "id=one&id=two", "id=%ff", "id=plain&cursor=", "id=plain&limit=101", "id=plain&unknown=x"} {
		f.Add(query)
	}
	f.Fuzz(func(t *testing.T, query string) {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.URL.RawQuery = query
		id, cursor, limit, ok := identityMetadataQuery(request)
		if !ok {
			return
		}
		values, err := url.ParseQuery(query)
		if err != nil || len(query) > 16<<10 || len(values["id"]) != 1 || values.Get("id") != id || !boundedString(id, 1, 128) ||
			limit < 1 || limit > 100 || len(cursor) > 2048 {
			t.Fatal("accepted a malformed identity or page bound")
		}
		for name, entries := range values {
			if len(entries) != 1 || name != "id" && name != "limit" && name != "cursor" || name == "cursor" && (entries[0] == "" || entries[0] != cursor) {
				t.Fatal("accepted a duplicate or unexpected query field")
			}
		}
	})
}

func TestItemTagsIdentityHTTPRequiresPasswordChange(t *testing.T) {
	auth := newTestAuth(t)
	setupAccount(t, auth, false)
	cookie, csrf := testCredentials(t, auth, initialPassword)
	response := respond(authHandler(t, auth), domainRequest(http.MethodGet, "/api/v1/item-tags-by-identity?id=any", "", cookie, csrf, "", ""))
	expectError(t, response, 403, "PASSWORD_CHANGE_REQUIRED")
	if response.Header().Get("ETag") != "" {
		t.Fatal("incomplete session received a membership proof")
	}
}

func TestItemTagsIdentityHTTPRequiresCompletedSessionAndStrictQuery(t *testing.T) {
	f := newItemTagsIdentityFixture(t)
	path := "/api/v1/item-tags-by-identity?id=" + url.QueryEscape(f.identities[2])
	for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		response := respond(f.handler, domainRequest(method, path, "", f.cookie, f.csrf, "item-tags-identity-method", `"7"`))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodGet {
			t.Fatal("identity route advertised a write method")
		}
	}
	for _, suffix := range []string{"", "?", "?id=", "?id=plain&id=other", "?id=%ff", "?id=%", "?id=plain;extra=x", "?id=plain&unknown=1", "?id=plain&limit=0", "?id=plain&limit=101", "?id=plain&limit=1&limit=2", "?id=plain&cursor=", "?id=plain&cursor=" + strings.Repeat("x", 2049), "?id=" + url.QueryEscape(strings.Repeat("界", 129)), "?id=plain&" + strings.Repeat("x", 16<<10)} {
		expectError(t, respond(f.handler, domainRequest(http.MethodGet, "/api/v1/item-tags-by-identity"+suffix, "", f.cookie, f.csrf, "", "")), 400, "INVALID_QUERY")
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = -1 },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	} {
		r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		mutate(r)
		expectError(t, respond(f.handler, r), 400, "INVALID_BODY")
	}
	r := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.URL.RawPath = "/api/v1/%69tem-tags-by-identity"
	expectError(t, respond(f.handler, r), 400, "INVALID_CATALOG_URL")
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.Header.Set("Origin", "https://foreign.test")
	expectError(t, respond(f.handler, r), 403, "ORIGIN_REJECTED")
	expectError(t, respond(f.handler, domainRequest(http.MethodGet, path, "", nil, "", "", "")), 401, "AUTHENTICATION_REQUIRED")
	r = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "item-tags-identity-revoke"); err != nil {
			t.Fatal(err)
		}
	}})
	response := respond(f.handler, r)
	expectError(t, response, 401, "AUTHENTICATION_REQUIRED")
	if strings.Contains(response.Body.String(), "Exact tag") || response.Header().Get("ETag") != "" {
		t.Fatal("revoked session received private membership or a proof")
	}
}
