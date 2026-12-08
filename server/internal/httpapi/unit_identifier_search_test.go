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

const unitIdentifierPath = "/api/v1/search/unit-identifiers"
const unitIdentifierReadKey = "unit-identifier-read-key"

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

func unitIdentifierJSON(t *testing.T, value string, limit int, cursor string) string {
	t.Helper()
	body := map[string]any{"value": value}
	if limit != 0 {
		body["limit"] = limit
	}
	if cursor != "" {
		body["cursor"] = cursor
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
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
	read := func(value string, limit int, cursor string) *httptest.ResponseRecorder {
		t.Helper()
		return call(http.MethodPost, unitIdentifierPath, unitIdentifierJSON(t, value, limit, cursor), unitIdentifierReadKey, "")
	}
	response := read(value, 0, "")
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
	emptyResponse := read(value+"x", 0, "")
	empty := unitIdentifierHTTPPage(t, emptyResponse)
	t.Logf("UNIT_IDENTIFIER_HTTP_EMPTY_CONTRACT %s", emptyResponse.Body.String())
	if len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("different serial unexpectedly matched")
	}
	firstPage := unitIdentifierHTTPPage(t, read(value, 1, ""))
	if len(firstPage.Data) != 1 || firstPage.NextCursor == nil {
		t.Fatal("shared serial did not produce a scoped continuation")
	}
	if response := call(http.MethodPost, "/api/v1/auth/logout", "", "unit-search-logout", ""); response.Code != http.StatusOK {
		t.Fatal("logout failed")
	}
	freshLogin()
	next := unitIdentifierHTTPPage(t, read(value, 1, *firstPage.NextCursor))
	if len(next.Data) != 1 || next.Data[0].UnitID == firstPage.Data[0].UnitID || next.NextCursor != nil {
		t.Fatal("fresh same-principal session lost the continuation")
	}
	expectError(t, read(value+"x", 1, *firstPage.NextCursor), 400, "INVALID_CURSOR")
	expectError(t, read(value, 2, *firstPage.NextCursor), 400, "INVALID_CURSOR")
	expectError(t, call(http.MethodGet, "/api/v1/search/barcodes?value=unrelated&limit=1&cursor="+url.QueryEscape(*firstPage.NextCursor), "", "", ""), 400, "INVALID_CURSOR")
	patched := ownedReply[store.Unit](t, call(http.MethodPatch, "/api/v1/units/"+a.ID, fmt.Sprintf(`{"serial_number":%q}`, a.AssetCode), "unit-search-dual", `"1"`), first.ID, 8)
	dual := unitIdentifierHTTPPage(t, read(patched.AssetCode, 0, ""))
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
	body := `{"value":"001"}`
	expectError(t, respond(handler, domainRequest(http.MethodPost, unitIdentifierPath, body, nil, "", unitIdentifierReadKey, "")), 401, "AUTHENTICATION_REQUIRED")
	badCSRF := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, "wrong", unitIdentifierReadKey, "")
	expectError(t, respond(handler, badCSRF), 403, "CSRF_REJECTED")
	badOrigin := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, csrf, unitIdentifierReadKey, "")
	badOrigin.Header.Set("Origin", "https://attacker.invalid")
	expectError(t, respond(handler, badOrigin), 403, "ORIGIN_REJECTED")
	badVersion := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, csrf, unitIdentifierReadKey, "")
	badVersion.Header.Set("X-HomeBox-Client-Version", "unsupported")
	expectError(t, respond(handler, badVersion), 426, "CLIENT_UPGRADE_REQUIRED")
	noKey := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, csrf, "", "")
	expectError(t, respond(handler, noKey), 400, "INVALID_IDEMPOTENCY_KEY")
	encoded := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, csrf, unitIdentifierReadKey, "")
	encoded.Header.Set("Content-Encoding", "gzip")
	expectError(t, respond(handler, encoded), 415, "UNSUPPORTED_MEDIA_TYPE")
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodDelete} {
		response := respond(handler, domainRequest(method, unitIdentifierPath, "", cookie, csrf, unitIdentifierReadKey, ""))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodPost {
			t.Fatal("wrong method did not advertise the single allowed read")
		}
	}
	rawPath := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, csrf, unitIdentifierReadKey, "")
	rawPath.URL.RawPath = "/api/v1/search/%75nit-identifiers"
	expectError(t, respond(handler, rawPath), 400, "INVALID_QUERY")
	query := domainRequest(http.MethodPost, unitIdentifierPath+"?value=private", body, cookie, csrf, unitIdentifierReadKey, "")
	response := respond(handler, query)
	expectError(t, response, 400, "INVALID_QUERY")
	if strings.Contains(response.Body.String(), "private") || strings.Contains(response.Body.String(), body) {
		t.Fatal("query or body appeared in an error response")
	}
	r := domainRequest(http.MethodPost, unitIdentifierPath, body, cookie, csrf, unitIdentifierReadKey, "")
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
	r := domainRequest(http.MethodPost, unitIdentifierPath, unitIdentifierJSON(t, original, 0, ""), cookie, csrf, unitIdentifierReadKey, "")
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
	page = unitIdentifierHTTPPage(t, respond(handler, domainRequest(http.MethodPost, unitIdentifierPath, unitIdentifierJSON(t, replacement, 0, ""), cookie, csrf, unitIdentifierReadKey, "")))
	if len(page.Data) != 1 || page.Data[0].UnitID != unit.ID || !page.Data[0].SerialNumberMatch {
		t.Fatal("identifier search did not use the actual post-body source")
	}
}

func TestUnitIdentifiersHTTPRequiresCompletedSession(t *testing.T) {
	auth := newTestAuth(t)
	setupAccount(t, auth, false)
	cookie, csrf := testCredentials(t, auth, initialPassword)
	response := respond(authHandler(t, auth), domainRequest(http.MethodPost, unitIdentifierPath, `{"value":"001"}`, cookie, csrf, unitIdentifierReadKey, ""))
	expectError(t, response, 403, "PASSWORD_CHANGE_REQUIRED")
}

func FuzzUnitIdentifierSearchBody(f *testing.F) {
	for _, body := range []string{`{"value":"001"}`, `{"value":"\u0000é"}`, `{"value":"x","limit":1}`, `{"value":"x","value":"y"}`, `{"value":"\ud800"}`} {
		f.Add(body)
	}
	f.Fuzz(func(t *testing.T, body string) {
		r := apiRequest(http.MethodPost, unitIdentifierPath, body)
		r.Header.Set("Content-Type", "application/json")
		value, cursor, limit, ok := readUnitIdentifierSearchBody(httptest.NewRecorder(), r, "fuzz")
		if ok && (len(body) > unitIdentifierSearchBodyLimit || !boundedString(value, 1, 10000) || limit < 1 || limit > 100 || cursor != "" && (!boundedString(cursor, 1, 2048) || len(cursor) > 2048)) {
			t.Fatal("accepted an invalid identifier body")
		}
	})
}

func TestUnitIdentifierSearchBodyBoundsAndExactValues(t *testing.T) {
	value := "  \x00é +%_001  "
	valid := unitIdentifierJSON(t, value, 100, strings.Repeat("😀", 512))
	atLimit := `{"value":"x"}` + strings.Repeat(" ", unitIdentifierSearchBodyLimit-len(`{"value":"x"}`))
	for _, body := range []string{valid, unitIdentifierJSON(t, strings.Repeat("😀", 10000), 0, ""), atLimit, `{"value":"x","limit":1e2}`} {
		r := apiRequest(http.MethodPost, unitIdentifierPath, body)
		r.Header.Set("Content-Type", "application/json")
		got, _, _, ok := readUnitIdentifierSearchBody(httptest.NewRecorder(), r, "test")
		if !ok || got == "" {
			t.Fatal("valid exact body rejected")
		}
		if body == valid && got != value {
			t.Fatal("body value was normalized")
		}
	}
	for _, tc := range []struct {
		body   string
		status int
		code   string
	}{
		{`{}`, 422, "VALIDATION_ERROR"}, {`{"value":""}`, 422, "VALIDATION_ERROR"},
		{`{"value":null}`, 422, "VALIDATION_ERROR"}, {`{"value":"x","value":"y"}`, 400, "INVALID_JSON"},
		{`{"value":"\ud800"}`, 400, "INVALID_JSON"}, {"{\"value\":\"" + string([]byte{0xff}) + "\"}", 400, "INVALID_JSON"},
		{`{"value":"x","extra":1}`, 422, "VALIDATION_ERROR"}, {`{"value":"x","limit":0}`, 422, "VALIDATION_ERROR"},
		{`{"value":"x","limit":101}`, 422, "VALIDATION_ERROR"}, {`{"value":"x","limit":1.5}`, 422, "VALIDATION_ERROR"},
		{`{"value":"x","cursor":""}`, 422, "VALIDATION_ERROR"}, {unitIdentifierJSON(t, strings.Repeat("a", 10001), 0, ""), 422, "VALIDATION_ERROR"},
		{unitIdentifierJSON(t, "x", 0, strings.Repeat("😀", 512)+"x"), 422, "VALIDATION_ERROR"}, {atLimit + " ", 413, "BODY_TOO_LARGE"},
	} {
		r := apiRequest(http.MethodPost, unitIdentifierPath, tc.body)
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		response.Header().Set("X-Request-ID", "test")
		_, _, _, ok := readUnitIdentifierSearchBody(response, r, "test")
		if ok {
			t.Fatal("invalid exact identifier body accepted")
		}
		expectError(t, response, tc.status, tc.code)
	}
}
