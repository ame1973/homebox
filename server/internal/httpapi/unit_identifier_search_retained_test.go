//go:build linux

package httpapi

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestUnitIdentifiersHTTPRetainedIDsCorruptionAndBoundedDiscovery(t *testing.T) {
	db, auth, _, cookie, csrf, path := recoveryHTTPFixture(t, false)
	handler := recoveryHTTPHandler(t, auth, nil)
	// Do not close an additional SQLite descriptor while Store is still open.
	raw, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout%285000%29"}).String())
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)
	conn, err := raw.Conn(t.Context())
	if err != nil {
		_ = db.Close()
		_ = raw.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	})
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	location := strings.Repeat("\x03", 128)
	value := "  \x00Shared é 001  "
	exec(`INSERT INTO locations(id,code,name,created_at,updated_at) VALUES(?,'BOUNDARY','Actual location','2026','2026')`, location)
	exec(`INSERT INTO projection_revisions VALUES('location',?,1)`, location)
	ids := make([]string, 0, 101)
	for index := 0; index < 101; index++ {
		itemID := strings.Repeat("\x01", 124) + fmt.Sprintf("%04d", index)
		unitID := strings.Repeat("\x02", 124) + fmt.Sprintf("%04d", index)
		ids = append(ids, unitID)
		exec(`INSERT INTO items(id,name,tracking_mode,notes,created_at,updated_at) VALUES(?,?,'individual','PRIVATE-LARGE-ITEM','2026','2026')`, itemID, strings.Repeat("\x04", 300))
		exec(`INSERT INTO projection_revisions VALUES('item',?,1)`, itemID)
		exec(`INSERT INTO item_units(id,item_id,location_id,asset_code,serial_number,notes,created_at,updated_at) VALUES(?,?,?,?,?,'PRIVATE-LARGE-UNIT','2026','2026')`, unitID, itemID, location, fmt.Sprintf("distinct-asset-%03d", index), value)
		exec(`INSERT INTO projection_revisions VALUES('unit',?,1)`, unitID)
	}
	counts := func() [4]int {
		t.Helper()
		var result [4]int
		err := conn.QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM api_idempotency),
 (SELECT COUNT(*) FROM mutation_events),(SELECT COUNT(*) FROM sync_changes),(SELECT COUNT(*) FROM security_audit)`).Scan(&result[0], &result[1], &result[2], &result[3])
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := counts()
	read := func(limit int, cursor string) *httptest.ResponseRecorder {
		t.Helper()
		return respond(handler, domainRequest(http.MethodPost, unitIdentifierPath, unitIdentifierJSON(t, value, limit, cursor), cookie, csrf, unitIdentifierReadKey, ""))
	}
	response := read(100, "")
	page := unitIdentifierHTTPPage(t, response)
	if len(page.Data) != 100 || page.NextCursor == nil || response.Body.Len() >= 1<<20 || strings.Contains(response.Body.String(), "PRIVATE-LARGE") {
		t.Fatal("bounded discovery page leaked source fields or lost a continuation", response.Code, response.Body.Len())
	}
	for index, row := range page.Data {
		if row.UnitID != ids[index] || row.LocationID == nil || *row.LocationID != location || row.ItemName != strings.Repeat("\x04", 300) || !row.SerialNumberMatch || row.AssetCodeMatch {
			t.Fatal("retained controls or exact ordered source changed", index)
		}
	}
	next := unitIdentifierHTTPPage(t, read(100, *page.NextCursor))
	if len(next.Data) != 1 || next.Data[0].UnitID != ids[100] || next.NextCursor != nil {
		t.Fatal("maximum-width control cursor did not preserve its continuation")
	}
	if after := counts(); after != before {
		t.Fatal("read-only POST created a receipt, mutation or sync change", before, after)
	}

	exec(`DELETE FROM projection_revisions WHERE entity_type='unit' AND entity_id=?`, ids[100])
	response = read(100, "")
	expectError(t, response, 503, "SERVICE_UNAVAILABLE")
	if strings.Contains(response.Body.String(), `"data":`) || strings.Contains(response.Body.String(), "PRIVATE-LARGE") {
		t.Fatal("invalid lookahead leaked a page prefix or source")
	}
	exec(`INSERT INTO projection_revisions VALUES('unit',?,1)`, ids[100])
	itemID := strings.Repeat("\x01", 124) + "0000"
	exec(`INSERT INTO item_units(id,item_id,asset_code,serial_number,created_at,updated_at) VALUES('',?,'invalid-empty-id',?,'2026','2026')`, itemID, value)
	exec(`INSERT INTO projection_revisions VALUES('unit','',1)`)
	expectError(t, read(0, ""), 503, "SERVICE_UNAVAILABLE")
	next = unitIdentifierHTTPPage(t, read(100, *page.NextCursor))
	if len(next.Data) != 1 || next.Data[0].UnitID != ids[100] || next.NextCursor != nil {
		t.Fatal("live continuation rescanned an earlier invalid source")
	}
}
