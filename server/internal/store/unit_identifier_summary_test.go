package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestUnitIdentifierSummariesMatchFullPagesAndInterchangeCursors(t *testing.T) {
	s, catalog, _, token, _, leaf := unitTextFixture(t)
	parent := leaf.ID
	for index := 0; index < 24; index++ {
		id := fmt.Sprintf("deep-location-%02d", index)
		execSQL(t, s.db, `INSERT INTO locations(id,parent_id,code,name,description,created_at,updated_at)
 VALUES(?,?,?,?,?,'2026','2026')`, id, parent, fmt.Sprintf("DEEP-%02d", index), "Deep location", strings.Repeat("PRIVATE-LOCATION", 600))
		execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('location',?,1)", id)
		parent = id
	}
	execSQL(t, s.db, "UPDATE item_units SET location_id=?,notes='PRIVATE-UNIT' WHERE id='unit-a'", parent)
	execSQL(t, s.db, "UPDATE items SET notes='PRIVATE-ITEM' WHERE id='item-a'")
	for index := 0; index < 16; index++ {
		id, asset := fmt.Sprintf("unit-deep-%02d", index), fmt.Sprintf("deep-asset-%02d", index)
		if index == 0 {
			asset = "SerialAlpha"
		}
		seedSearchUnit(t, s, id, "item-a", asset, testPointer("SerialAlpha"), "PRIVATE-UNIT")
		execSQL(t, s.db, "UPDATE item_units SET location_id=? WHERE id=?", parent, id)
	}
	seedSearchUnit(t, s, "unit-last", "item-b", "last-asset", testPointer("SerialAlpha"), "PRIVATE-UNIT")
	execSQL(t, s.db, "UPDATE item_units SET status='disposed' WHERE id='unit-last'")
	execSQL(t, s.db, "UPDATE items SET status='archived' WHERE id='item-b'")
	before := domainState(t, s)

	// A summary exposes only the discovery fields, not retained full sources.
	if reflect.TypeOf(UnitIdentifierSummary{}).NumField() != 8 {
		t.Fatal("summary contains extra fields")
	}
	fullCursor, summaryCursor := "", ""
	count, deep, dual, disposed := 0, false, false, false
	for {
		full, err := catalog.SearchUnitIdentifiers(t.Context(), token, "SerialAlpha", fullCursor, 5)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", summaryCursor, 5)
		if err != nil || summary.Data == nil || len(summary.Data) != len(full.Data) || (summary.NextCursor == nil) != (full.NextCursor == nil) {
			t.Fatal("summary and full page differ", summary, err)
		}
		for index, match := range full.Data {
			row := summary.Data[index]
			want := UnitIdentifierSummary{
				UnitID: match.Unit.ID, ItemID: match.Item.ID, ItemName: match.Item.Name, ItemStatus: match.Item.Status,
				UnitStatus: match.Unit.Status, LocationID: match.Unit.LocationID,
				AssetCodeMatch: match.AssetCodeMatch, SerialNumberMatch: match.SerialNumberMatch,
			}
			if !reflect.DeepEqual(row, want) {
				t.Fatal("summary changed actual source evidence", row, want)
			}
			if match.Unit.LocationID != nil && *match.Unit.LocationID == parent {
				if len(match.LocationPath) != 26 || match.LocationPath[25].ID != parent {
					t.Fatal("full lookup lost deep ancestry", match.Unit.ID)
				}
				deep = true
			}
			dual = dual || row.AssetCodeMatch && row.SerialNumberMatch
			disposed = disposed || row.ItemStatus == "archived" && row.UnitStatus == "disposed" && row.LocationID == nil
			count++
		}
		encoded, err := json.Marshal(summary)
		if err != nil || strings.Contains(string(encoded), "PRIVATE-") || strings.Contains(string(encoded), "SerialAlpha") {
			t.Fatal("summary leaked unrelated full source fields", err)
		}
		if full.NextCursor == nil {
			break
		}
		// Both APIs use the same live scope, even when the producer changes.
		fullCursor, summaryCursor = *summary.NextCursor, *full.NextCursor
	}
	if count != 18 || !deep || !dual || !disposed {
		t.Fatal("fixture did not exercise every discovery case", count, deep, dual, disposed)
	}
	t.Run("synthetic allocation comparison", func(t *testing.T) {
		full := testing.Benchmark(func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "SerialAlpha", "", 100)
				if err != nil || len(page.Data) != 18 {
					b.Fatal("full source page failed", err)
				}
				runtime.KeepAlive(page)
			}
		})
		summary := testing.Benchmark(func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", "", 100)
				if err != nil || len(page.Data) != 18 {
					b.Fatal("summary page failed", err)
				}
				runtime.KeepAlive(page)
			}
		})
		t.Logf("synthetic full: %d bytes/op, %d allocations/op; summary: %d bytes/op, %d allocations/op", full.AllocedBytesPerOp(), full.AllocsPerOp(), summary.AllocedBytesPerOp(), summary.AllocsPerOp())
	})
	for table, value := range domainState(t, s) {
		if table != "sessions" && value != before[table] {
			t.Fatal("summary lookup modified source or projections", table)
		}
	}
}

func TestUnitIdentifierSummariesWithholdDamagedSelectedSourceAndLookahead(t *testing.T) {
	s, catalog, _, token, root, leaf := unitTextFixture(t)
	otherRoot, otherLeaf := "summary-root", "summary-leaf"
	execSQL(t, s.db, `INSERT INTO locations(id,code,name,created_at,updated_at) VALUES(?,'SUMMARY-ROOT','Other root','2026','2026')`, otherRoot)
	execSQL(t, s.db, `INSERT INTO locations(id,parent_id,code,name,created_at,updated_at) VALUES(?,?,'SUMMARY-LEAF','Other leaf','2026','2026')`, otherLeaf, otherRoot)
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('location',?,1),('location',?,1)", otherRoot, otherLeaf)
	seedSearchUnit(t, s, "unit-z", "item-b", "summary-lookahead", testPointer("SerialAlpha"), "")
	execSQL(t, s.db, "UPDATE item_units SET location_id=? WHERE id='unit-z'", otherLeaf)

	tests := []struct {
		name          string
		damage, reset func(*testing.T)
	}{
		{"selected empty identity", func(t *testing.T) {
			seedSearchUnit(t, s, "", "item-a", "summary-empty", testPointer("SerialAlpha"), "")
		}, func(t *testing.T) {
			execSQL(t, s.db, "DELETE FROM item_units WHERE id=''")
			execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='unit' AND entity_id=''")
		}},
		{"selected deleted ancestor", func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET deleted_at='2026' WHERE id=?", root.ID) }, func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET deleted_at=NULL WHERE id=?", root.ID) }},
		{"selected cyclic ancestor", func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET parent_id=? WHERE id=?", leaf.ID, root.ID) }, func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET parent_id=NULL WHERE id=?", root.ID) }},
		{"lookahead unit revision", func(t *testing.T) {
			execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='unit' AND entity_id='unit-z'")
		}, func(t *testing.T) { execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('unit','unit-z',1)") }},
		{"lookahead owner tracking", func(t *testing.T) { execSQL(t, s.db, "UPDATE items SET tracking_mode='quantity' WHERE id='item-b'") }, func(t *testing.T) { execSQL(t, s.db, "UPDATE items SET tracking_mode='individual' WHERE id='item-b'") }},
		{"lookahead invalid owner", func(t *testing.T) {
			execSQL(t, s.db, "UPDATE items SET name=CAST(X'FF' AS TEXT) WHERE id='item-b'")
		}, func(t *testing.T) { execSQL(t, s.db, "UPDATE items SET name='AnotherProduct' WHERE id='item-b'") }},
		{"lookahead deleted ancestor", func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET deleted_at='2026' WHERE id=?", otherRoot) }, func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET deleted_at=NULL WHERE id=?", otherRoot) }},
		{"lookahead ancestor revision", func(t *testing.T) {
			execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='location' AND entity_id=?", otherRoot)
		}, func(t *testing.T) {
			execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('location',?,1)", otherRoot)
		}},
		{"lookahead cyclic ancestor", func(t *testing.T) {
			execSQL(t, s.db, "UPDATE locations SET parent_id=? WHERE id=?", otherLeaf, otherRoot)
		}, func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET parent_id=NULL WHERE id=?", otherRoot) }},
		{"lookahead invalid ancestor text", func(t *testing.T) {
			execSQL(t, s.db, "UPDATE locations SET description=CAST(X'FF' AS TEXT) WHERE id=?", otherRoot)
		}, func(t *testing.T) { execSQL(t, s.db, "UPDATE locations SET description='' WHERE id=?", otherRoot) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.damage(t)
			defer tc.reset(t)
			before := domainState(t, s)
			page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", "", 1)
			if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
				t.Fatal("damaged selected source or lookahead returned a prefix", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestUnitIdentifierSummariesEnforceInputCursorAndTransactionBoundaries(t *testing.T) {
	var absent *Catalog
	if page, err := absent.SearchUnitIdentifierSummaries(t.Context(), "", "x", "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("nil catalog returned a page", page, err)
	}
	s, catalog, auth, token, _, _ := unitTextFixture(t)
	seedSearchUnit(t, s, "unit-z", "item-a", "summary-second", testPointer("SerialAlpha"), "")
	for index, value := range []string{"\x00", "  é 001  ", strings.Repeat("😀", 10000)} {
		id := fmt.Sprintf("summary-boundary-%d", index)
		seedSearchUnit(t, s, id, "item-a", fmt.Sprintf("summary-asset-%d", index), &value, "")
		page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, value, "", 1)
		if err != nil || len(page.Data) != 1 || page.Data[0].UnitID != id || !page.Data[0].SerialNumberMatch || page.Data[0].AssetCodeMatch || page.NextCursor != nil {
			t.Fatal("exact retained boundary changed", index, err)
		}
	}
	empty, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "not-a-match", "", 1)
	if err != nil || empty.Data == nil || len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("empty summary page changed", empty, err)
	}
	for _, tc := range []struct {
		value, cursor string
		limit         int
	}{
		{"", "", 1}, {string([]byte{0xff}), "", 1}, {strings.Repeat("😀", 10001), "", 1},
		{"SerialAlpha", "", 0}, {"SerialAlpha", "", 101}, {"SerialAlpha", strings.Repeat("x", 2049), 1},
	} {
		if page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, tc.value, tc.cursor, tc.limit); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid input returned a page", page, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := catalog.SearchUnitIdentifierSummaries(ctx, token, "SerialAlpha", "", 1); !errors.Is(err, context.Canceled) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("cancelled read returned a page", page, err)
	}
	if page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), "bad-session", "SerialAlpha", "", 1); !errors.Is(err, ErrAuthentication) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("invalid session returned a page", page, err)
	}
	first, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", "", 1)
	if err != nil || first.NextCursor == nil {
		t.Fatal("fixture has no continuation", first, err)
	}
	for _, tc := range []struct {
		value  string
		limit  int
		cursor string
	}{{"other", 1, *first.NextCursor}, {"SerialAlpha", 2, *first.NextCursor}, {"SerialAlpha", 1, *first.NextCursor + "x"}} {
		if page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, tc.value, tc.cursor, tc.limit); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("differently scoped cursor returned a page", page, err)
		}
	}
	for _, failure := range []string{"ignored activity", "late revocation", "deferred commit", "signing key"} {
		t.Run(failure, func(t *testing.T) {
			before := domainState(t, s)
			switch failure {
			case "ignored activity":
				execSQL(t, s.db, `CREATE TRIGGER summary_failure BEFORE UPDATE OF last_seen_at ON sessions BEGIN SELECT RAISE(IGNORE); END`)
			case "late revocation":
				execSQL(t, s.db, `CREATE TRIGGER summary_failure AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id; END`)
			case "deferred commit":
				execSQL(t, s.db, `CREATE TABLE summary_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED)`)
				execSQL(t, s.db, `CREATE TRIGGER summary_failure AFTER UPDATE OF last_seen_at ON sessions BEGIN INSERT INTO summary_guard VALUES('missing'); END`)
			case "signing key":
				secret := auth.serverSecret
				auth.serverSecret = nil
				defer func() { auth.serverSecret = secret }()
			}
			if failure != "signing key" {
				defer execSQL(t, s.db, "DROP TRIGGER summary_failure")
			}
			page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", "", 1)
			if err == nil || !reflect.ValueOf(page).IsZero() {
				t.Fatal("failed transaction returned a prefix", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
	clock := auth.now
	base := clock()
	auth.now = func() time.Time { return base.Add(metadataCursorLifetime) }
	if page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", *first.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("expired continuation returned a page", page, err)
	}
	auth.now = clock
	if _, err := auth.Logout(t.Context(), token, "summary-logout"); err != nil {
		t.Fatal(err)
	}
	_, token = login(t, auth)
	if page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", *first.NextCursor, 1); err != nil || len(page.Data) != 1 || page.Data[0].UnitID != "unit-z" {
		t.Fatal("fresh session of the same principal lost its continuation", page, err)
	}
	execSQL(t, s.db, "UPDATE sync_state SET dataset_epoch='summary-restored'")
	_, token = login(t, auth)
	if page, err := catalog.SearchUnitIdentifierSummaries(t.Context(), token, "SerialAlpha", *first.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("continuation crossed a restored dataset", page, err)
	}
}
