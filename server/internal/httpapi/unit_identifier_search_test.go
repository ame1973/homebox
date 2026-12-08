package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"

	"homebox/internal/store"
)

type unitIdentifierHTTPRow struct {
	UnitID            string  `json:"unit_id"`
	ItemID            string  `json:"item_id"`
	ItemName          string  `json:"item_name"`
	ItemStatus        string  `json:"item_status"`
	UnitStatus        string  `json:"unit_status"`
	LocationID        *string `json:"location_id"`
	AssetCodeMatch    bool    `json:"asset_code_match"`
	SerialNumberMatch bool    `json:"serial_number_match"`
}

type unitIdentifierHTTPResult struct {
	Data       []unitIdentifierHTTPRow `json:"data"`
	NextCursor *string                 `json:"next_cursor"`
}

func unitIdentifierHTTPPage(t *testing.T, response *httptest.ResponseRecorder) unitIdentifierHTTPResult {
	t.Helper()
	var page unitIdentifierHTTPResult
	var fields map[string]json.RawMessage
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil || json.Unmarshal(response.Body.Bytes(), &fields) != nil ||
		len(fields) != 2 || fields["next_cursor"] == nil || page.Data == nil || response.Header().Get("ETag") != "" ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("invalid exact Unit identifier page: status %d", response.Code)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(fields["data"], &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if len(row) != 8 || row["unit_id"] == nil || row["item_id"] == nil || row["item_name"] == nil || row["item_status"] == nil ||
			row["unit_status"] == nil || row["location_id"] == nil || row["asset_code_match"] == nil || row["serial_number_match"] == nil {
			t.Fatal("search leaked extra fields or returned incomplete evidence")
		}
	}
	return page
}

func exerciseUnitIdentifierHTTP(t *testing.T, call func(string, string, string, string, string) *httptest.ResponseRecorder, freshLogin func()) {
	t.Helper()
	place := responseLocation(t, call(http.MethodPost, "/api/v1/locations", `{"code":"UNIT-PLACE","name":"Actual place"}`, "unit-search-place", ""))
	first := catalogReply(t, call(http.MethodPost, "/api/v1/items", `{"name":"First owner","notes":"PRIVATE-ITEM-NOTE"}`, "unit-search-owner-a", ""))
	second := catalogReply(t, call(http.MethodPost, "/api/v1/items", `{"name":"Second owner"}`, "unit-search-owner-b", ""))
	const value = "PrivateSerial-001"
	create := func(owner, key string) store.Unit {
		t.Helper()
		body := fmt.Sprintf(`{"location_id":%q,"serial_number":%q,"notes":"PRIVATE-UNIT-NOTE"}`, place.ID, value)
		return ownedReply[store.Unit](t, call(http.MethodPost, "/api/v1/items/"+owner+"/units", body, key, `"1"`), owner, 8)
	}
	a, b := create(first.ID, "unit-search-a"), create(second.ID, "unit-search-b")
	b = ownedReply[store.Unit](t, call(http.MethodPost, "/api/v1/units/"+b.ID+"/status", `{"status":"disposed","disposal_kind":"donated"}`, "unit-search-dispose-b", `"1"`), second.ID, 8)
	archived := catalogReply(t, call(http.MethodPost, "/api/v1/items/"+second.ID+"/archive", `{}`, "unit-search-archive-b", `"3"`))
	if archived.Status != "archived" || b.Status != "disposed" {
		t.Fatal("fixture did not retain the archived/disposed sources")
	}
	base := "/api/v1/search/unit-identifiers?value=" + url.QueryEscape(value)
	response := call(http.MethodGet, base, "", "", "")
	page := unitIdentifierHTTPPage(t, response)
	t.Logf("UNIT_IDENTIFIER_HTTP_FULL_CONTRACT %s", response.Body.String())
	if len(page.Data) != 2 || page.NextCursor != nil || strings.Contains(response.Body.String(), value) || strings.Contains(response.Body.String(), "PRIVATE-") {
		t.Fatal("shared search lost matches or exposed private serial/source fields", response.Code)
	}
	ids := []string{a.ID, b.ID}
	sort.Strings(ids)
	for index, row := range page.Data {
		if row.UnitID != ids[index] || row.LocationID == nil || *row.LocationID != place.ID || row.AssetCodeMatch || !row.SerialNumberMatch {
			t.Fatal("search changed exact identity, placement or serial evidence", row)
		}
		if row.UnitID == b.ID && (row.ItemID != second.ID || row.ItemName != second.Name || row.ItemStatus != "archived" || row.UnitStatus != "disposed") {
			t.Fatal("archived/disposed context was changed", row)
		}
	}
	emptyResponse := call(http.MethodGet, base+"x", "", "", "")
	empty := unitIdentifierHTTPPage(t, emptyResponse)
	t.Logf("UNIT_IDENTIFIER_HTTP_EMPTY_CONTRACT %s", emptyResponse.Body.String())
	if len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("different serial unexpectedly matched")
	}
	firstPage := unitIdentifierHTTPPage(t, call(http.MethodGet, base+"&limit=1", "", "", ""))
	if len(firstPage.Data) != 1 || firstPage.NextCursor == nil {
		t.Fatal("shared serial did not produce a scoped continuation")
	}
	if response := call(http.MethodPost, "/api/v1/auth/logout", "", "unit-search-logout", ""); response.Code != http.StatusOK {
		t.Fatal("logout failed")
	}
	freshLogin()
	next := unitIdentifierHTTPPage(t, call(http.MethodGet, base+"&limit=1&cursor="+url.QueryEscape(*firstPage.NextCursor), "", "", ""))
	if len(next.Data) != 1 || next.Data[0].UnitID == firstPage.Data[0].UnitID || next.NextCursor != nil {
		t.Fatal("fresh same-principal session lost the continuation")
	}
	expectError(t, call(http.MethodGet, base+"x&limit=1&cursor="+url.QueryEscape(*firstPage.NextCursor), "", "", ""), 400, "INVALID_CURSOR")
	expectError(t, call(http.MethodGet, base+"&limit=2&cursor="+url.QueryEscape(*firstPage.NextCursor), "", "", ""), 400, "INVALID_CURSOR")
	expectError(t, call(http.MethodGet, "/api/v1/search/barcodes?value="+url.QueryEscape(value)+"&limit=1&cursor="+url.QueryEscape(*firstPage.NextCursor), "", "", ""), 400, "INVALID_CURSOR")
	patched := ownedReply[store.Unit](t, call(http.MethodPatch, "/api/v1/units/"+a.ID, fmt.Sprintf(`{"serial_number":%q}`, a.AssetCode), "unit-search-dual", `"1"`), first.ID, 8)
	dual := unitIdentifierHTTPPage(t, call(http.MethodGet, "/api/v1/search/unit-identifiers?value="+url.QueryEscape(patched.AssetCode), "", "", ""))
	if len(dual.Data) != 1 || dual.Data[0].UnitID != a.ID || !dual.Data[0].AssetCodeMatch || !dual.Data[0].SerialNumberMatch {
		t.Fatal("dual exact match was duplicated or lost an evidence flag", dual)
	}
}

func TestUnitIdentifiersHTTPRealSourcesAndFreshSession(t *testing.T) {
	auth, handler, cookie, csrf := domainHTTPFixture(t)
	call := func(method, path, body, key, revision string) *httptest.ResponseRecorder {
		return respond(handler, domainRequest(method, path, body, cookie, csrf, key, revision))
	}
	exerciseUnitIdentifierHTTP(t, call, func() { cookie, csrf = testCredentials(t, auth, changedPassword) })
}

func TestUnitIdentifiersHTTPThroughVerifiedTLS(t *testing.T) {
	call, login := domainTLSFixture(t)
	exerciseUnitIdentifierHTTP(t, call, login)
}

func TestUnitIdentifiersHTTPAdmissionAndLateSessionRevocation(t *testing.T) {
	auth, handler, cookie, csrf := domainHTTPFixture(t)
	path := "/api/v1/search/unit-identifiers?value=001"
	expectError(t, respond(handler, domainRequest(http.MethodGet, path, "", nil, "", "", "")), 401, "AUTHENTICATION_REQUIRED")
	expectError(t, respond(handler, domainRequest(http.MethodGet, path, "unexpected", cookie, csrf, "", "")), 400, "INVALID_BODY")
	encoded := domainRequest(http.MethodGet, path, "", cookie, csrf, "", "")
	encoded.Header.Set("Content-Encoding", "gzip")
	expectError(t, respond(handler, encoded), 400, "INVALID_BODY")
	for _, method := range []string{http.MethodPost, http.MethodHead, http.MethodDelete} {
		response := respond(handler, domainRequest(method, path, "", cookie, csrf, "unit-identifier-method-key", ""))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodGet {
			t.Fatal("wrong method did not advertise the single allowed read")
		}
	}
	rawPath := domainRequest(http.MethodGet, path, "", cookie, csrf, "", "")
	rawPath.URL.RawPath = "/api/v1/search/%75nit-identifiers"
	expectError(t, respond(handler, rawPath), 400, "INVALID_QUERY")
	r := domainRequest(http.MethodGet, path, "", cookie, csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := auth.Logout(t.Context(), cookie.Value, "unit-identifier-body-revoke"); err != nil {
			t.Fatal(err)
		}
	}})
	expectError(t, respond(handler, r), 401, "AUTHENTICATION_REQUIRED")
}

func TestUnitIdentifiersHTTPRechecksSourceAfterBodyReading(t *testing.T) {
	auth, handler, cookie, csrf := domainHTTPFixture(t)
	catalog, err := store.NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := store.NewInventory(auth)
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Create(t.Context(), cookie.Value, "unit-search-body-item", store.ItemCreate{Name: "Body-time owner"})
	if err != nil {
		t.Fatal(err)
	}
	original, replacement := "OriginalSerial", "ChangedSerial"
	unit, err := inventory.CreateUnit(t.Context(), cookie.Value, "unit-search-body-unit", item.ID, item.Revision, store.UnitCreate{SerialNumber: &original})
	if err != nil {
		t.Fatal(err)
	}
	r := domainRequest(http.MethodGet, "/api/v1/search/unit-identifiers?value="+original, "", cookie, csrf, "", "")
	r.Body = io.NopCloser(&beforeRead{Reader: r.Body, before: func() {
		if _, err := inventory.PatchUnit(t.Context(), cookie.Value, "unit-search-body-patch", unit.ID, unit.Revision,
			store.UnitPatch{SerialNumber: store.NullableString{Set: true, Value: &replacement}}); err != nil {
			t.Fatal(err)
		}
	}})
	page := unitIdentifierHTTPPage(t, respond(handler, r))
	if len(page.Data) != 0 || page.NextCursor != nil {
		t.Fatal("identifier search returned a source changed while the body was read")
	}
	page = unitIdentifierHTTPPage(t, respond(handler, domainRequest(http.MethodGet, "/api/v1/search/unit-identifiers?value="+replacement, "", cookie, csrf, "", "")))
	if len(page.Data) != 1 || page.Data[0].UnitID != unit.ID || !page.Data[0].SerialNumberMatch {
		t.Fatal("identifier search did not use the actual post-body source")
	}
}

func TestUnitIdentifiersHTTPRequiresCompletedSession(t *testing.T) {
	auth := newTestAuth(t)
	setupAccount(t, auth, false)
	cookie, csrf := testCredentials(t, auth, initialPassword)
	response := respond(authHandler(t, auth), domainRequest(http.MethodGet, "/api/v1/search/unit-identifiers?value=001", "", cookie, csrf, "", ""))
	expectError(t, response, 403, "PASSWORD_CHANGE_REQUIRED")
}

func FuzzUnitIdentifierSearchQuery(f *testing.F) {
	for _, query := range []string{"value=001", "value=%00e%CC%81", "value=%FF", "value=x&limit=1", "value=x&value=y"} {
		f.Add(query)
	}
	f.Fuzz(func(t *testing.T, query string) {
		r := apiRequest(http.MethodGet, "/api/v1/search/unit-identifiers", "")
		r.URL.RawQuery = query
		value, cursor, limit, ok := unitIdentifierSearchQuery(httptest.NewRecorder(), r, "fuzz")
		if ok && (len(query) > 16<<10 || !boundedString(value, 1, 10000) || limit < 1 || limit > 100 || cursor != "" && !boundedString(cursor, 1, 2048)) {
			t.Fatal("accepted an invalid identifier query")
		}
	})
}

func TestUnitIdentifierSearchQueryBoundsAndExactValues(t *testing.T) {
	value := "  \x00é +%_001  "
	valid := url.Values{"value": {value}, "limit": {"100"}, "cursor": {"opaque"}}.Encode()
	atRawLimit := "value=" + strings.Repeat("a", 10000)
	atRawLimit += strings.Repeat("&", (16<<10)-len(atRawLimit))
	for _, query := range []string{valid, "value=" + strings.Repeat("a", 10000), atRawLimit} {
		response := httptest.NewRecorder()
		got, _, _, ok := unitIdentifierSearchQuery(response, apiRequest(http.MethodGet, "/api/v1/search/unit-identifiers?"+query, ""), "test")
		if !ok || got == "" {
			t.Fatal("valid exact query rejected", query, response.Code)
		}
		if query == valid && got != value {
			t.Fatal("query value was normalized")
		}
	}
	for _, query := range []string{"", "value=", "value=one&value=two", "value=%FF", "value=%", "value=one&unknown=x", "value=one&limit=0", "value=one&limit=101", "value=one&cursor=", "value=one&cursor=%FF", "value=" + strings.Repeat("a", 10001), "value=x&cursor=" + strings.Repeat("a", 2049), "value=x&" + strings.Repeat("a", 16384)} {
		response := httptest.NewRecorder()
		response.Header().Set("X-Request-ID", "test")
		_, _, _, ok := unitIdentifierSearchQuery(response, apiRequest(http.MethodGet, "/api/v1/search/unit-identifiers?"+query, ""), "test")
		if ok {
			t.Fatal("invalid exact identifier query accepted", query)
		}
		expectError(t, response, 400, "INVALID_QUERY")
	}
}
