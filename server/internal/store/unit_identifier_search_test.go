package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSearchUnitIdentifiersReturnsEveryExactSourceAndActualLocation(t *testing.T) {
	s, catalog, _, token, root, leaf := unitTextFixture(t)
	seedSearchUnit(t, s, "unit-d", "item-a", "SerialAlpha", testPointer("SerialAlpha"), "Dual identity")
	seedSearchUnit(t, s, "unit-e", "item-b", "UnrelatedAsset", testPointer("SerialAlpha"), "Shared serial")
	execSQL(t, s.db, "UPDATE item_units SET location_id=?,status='disposed' WHERE id='unit-e'", root.ID)
	execSQL(t, s.db, "UPDATE items SET status='archived' WHERE id='item-b'")
	before := domainState(t, s)

	page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "SerialAlpha", "", 10)
	if err != nil || page.Data == nil || len(page.Data) != 3 || page.NextCursor != nil {
		t.Fatal("shared exact serial did not return all independent Units", page, err)
	}
	for index, expected := range []struct {
		id, itemID    string
		asset, serial bool
		path          []string
	}{
		{"unit-a", "item-a", false, true, []string{root.ID, leaf.ID}},
		{"unit-d", "item-a", true, true, []string{}},
		{"unit-e", "item-b", false, true, []string{root.ID}},
	} {
		match := page.Data[index]
		if match.Unit.ID != expected.id || match.Unit.ItemID != expected.itemID || match.Item.ID != expected.itemID ||
			match.AssetCodeMatch != expected.asset || match.SerialNumberMatch != expected.serial || match.LocationPath == nil || len(match.LocationPath) != len(expected.path) {
			t.Fatal("identity evidence or ownership was lost", match)
		}
		for i, id := range expected.path {
			if match.LocationPath[i].ID != id {
				t.Fatal("location path did not use actual ancestry", match.LocationPath)
			}
		}
	}
	if page.Data[2].Unit.Status != "disposed" || page.Data[2].Item.Status != "archived" {
		t.Fatal("retained lifecycle status was changed or hidden")
	}
	asset, err := catalog.SearchUnitIdentifiers(t.Context(), token, "AssetA", "", 10)
	if err != nil || len(asset.Data) != 1 || asset.Data[0].Unit.ID != "unit-a" || !asset.Data[0].AssetCodeMatch || asset.Data[0].SerialNumberMatch {
		t.Fatal("asset-code match was confused with its different serial", asset, err)
	}
	for _, different := range []string{"serialalpha", " SerialAlpha", "SerialAlpha\n", "Serial", "PendingPrivateOCR"} {
		empty, err := catalog.SearchUnitIdentifiers(t.Context(), token, different, "", 10)
		if err != nil || empty.Data == nil || len(empty.Data) != 0 || empty.NextCursor != nil {
			t.Fatal("exact lookup normalized input or used unrelated OCR/text", different, empty, err)
		}
	}
	encoded, err := json.Marshal(page)
	if err != nil || strings.Contains(string(encoded), "PendingPrivateOCR") || strings.Contains(string(encoded), token) {
		t.Fatal("private machine candidate or session credential escaped", err)
	}
	for table, value := range domainState(t, s) {
		if table != "sessions" && value != before[table] {
			t.Fatal("exact lookup modified source or publication", table)
		}
	}
}

func TestSearchUnitIdentifiersPagesPreserveExactValuesAndScopedCursors(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	seedCatalogItem(t, taxonomy, token, "owner", nil)
	value := "  Shared\x00 é 001  "
	ids := []string{strings.Repeat("\x00", 128), "\x00unit\r\n", "a/b\\", "家😀", strings.Repeat("😀", 128)}
	for index := 0; index < 205; index++ {
		ids = append(ids, fmt.Sprintf("unit-%03d", index))
	}
	for index, id := range ids {
		code := fmt.Sprintf("asset-%03d", index)
		if index == 1 {
			code = value
		}
		seedSearchUnit(t, s, id, "owner", code, &value, "")
	}
	first, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, "", 1)
	if err != nil || len(first.Data) != 1 || first.Data[0].Unit.ID != strings.Repeat("\x00", 128) || first.NextCursor == nil {
		t.Fatal("maximum control identity was not the first cursor position", first, err)
	}
	second, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, *first.NextCursor, 1)
	if err != nil || len(second.Data) != 1 || second.Data[0].Unit.ID != "\x00unit\r\n" || !second.Data[0].AssetCodeMatch || !second.Data[0].SerialNumberMatch {
		t.Fatal("dual match was duplicated or cursor changed its exact identity", second, err)
	}
	parts := strings.Split(*first.NextCursor, ".")
	if len(parts) != 2 {
		t.Fatal("invalid cursor envelope")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || strings.Contains(string(body), value) || strings.Contains(string(body), token) {
		t.Fatal("cursor contained its query or credential as a field", err)
	}
	var scope metadataCursor
	if err := json.Unmarshal(body, &scope); err != nil {
		t.Fatal(err)
	}
	scope.AdminID = "other-principal"
	foreign, err := encodeMetadataCursor(auth, "unit-identifier-cursor-v1:"+authDigest(value), scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value, cursor string
		limit         int
	}{{strings.TrimSpace(value), *first.NextCursor, 1}, {value, *first.NextCursor, 2}, {value, *first.NextCursor + "x", 1}, {value, "unsigned", 1}, {value, foreign, 1}} {
		page, err := catalog.SearchUnitIdentifiers(t.Context(), token, tc.value, tc.cursor, tc.limit)
		if !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid or differently scoped cursor returned a prefix", page, err)
		}
	}
	count, cursor, previous := 0, "", ""
	for {
		page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, cursor, 50)
		if err != nil || page.Data == nil || len(page.Data) == 0 || len(page.Data) > 50 {
			t.Fatal("valid exact page failed", page, err)
		}
		for _, match := range page.Data {
			if previous != "" && match.Unit.ID <= previous {
				t.Fatal("exact pages duplicated or reordered an ID")
			}
			previous = match.Unit.ID
			count++
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if count != len(ids) {
		t.Fatal("exact pages lost or duplicated a shared serial", count, len(ids))
	}
	base := auth.now()
	auth.now = func() time.Time { return base.Add(metadataCursorLifetime) }
	if page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, *first.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("expired continuation returned a page", page, err)
	}
	auth.now = func() time.Time { return base }
	if _, err := auth.Logout(t.Context(), token, "unit-identifier-logout"); err != nil {
		t.Fatal(err)
	}
	_, token = login(t, auth)
	if page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, *first.NextCursor, 1); err != nil || len(page.Data) != 1 || page.Data[0].Unit.ID != "\x00unit\r\n" {
		t.Fatal("a fresh session of the same principal could not continue", page, err)
	}
	execSQL(t, s.db, "UPDATE sync_state SET dataset_epoch='unit-identifiers-restored'")
	_, token = login(t, auth)
	if page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, *first.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("continuation crossed a restored dataset", page, err)
	}
}

func TestSearchUnitIdentifiersWithholdsInvalidSourceAndLookahead(t *testing.T) {
	for _, damage := range []string{"empty identity", "missing unit counter", "wrong tracking", "deleted location", "cyclic location", "invalid lookahead"} {
		t.Run(damage, func(t *testing.T) {
			s, catalog, _, token, root, leaf := unitTextFixture(t)
			switch damage {
			case "empty identity":
				seedSearchUnit(t, s, "", "item-a", "InvalidEmptyID", testPointer("SerialAlpha"), "")
			case "missing unit counter":
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='unit' AND entity_id='unit-a'")
			case "wrong tracking":
				execSQL(t, s.db, "UPDATE items SET tracking_mode='quantity' WHERE id='item-a'")
			case "deleted location":
				execSQL(t, s.db, "UPDATE locations SET deleted_at='2026' WHERE id=?", leaf.ID)
			case "cyclic location":
				execSQL(t, s.db, "UPDATE locations SET parent_id=? WHERE id=?", leaf.ID, root.ID)
			case "invalid lookahead":
				seedSearchUnit(t, s, "unit-z", "item-a", "InvalidLookahead", testPointer("SerialAlpha"), "")
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='unit' AND entity_id='unit-z'")
			}
			before := domainState(t, s)
			page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "SerialAlpha", "", 1)
			if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
				t.Fatal("damaged selected source or lookahead returned a prefix", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestSearchUnitIdentifiersPreservesRetainedBoundariesAndIgnoresOutOfScopeCorruption(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	seedCatalogItem(t, taxonomy, token, "owner", nil)
	values := []string{" ", "001", "\x00", "é", strings.Repeat("😀", 10000)}
	for index, value := range values {
		seedSearchUnit(t, s, fmt.Sprintf("boundary-%d", index), "owner", fmt.Sprintf("asset-%d", index), &value, "")
	}
	// An unrelated invalid identity is outside an exact equality query's scope.
	seedSearchUnit(t, s, "", "owner", "unrelated-invalid-id", testPointer("unrelated"), "")
	for index, value := range values {
		page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, "", 10)
		if err != nil || len(page.Data) != 1 || page.Data[0].Unit.ID != fmt.Sprintf("boundary-%d", index) || !page.Data[0].SerialNumberMatch || page.Data[0].AssetCodeMatch {
			t.Fatal("exact value was trimmed, normalized, truncated or escaped its scope", index, err)
		}
	}
	for _, value := range []string{"1", "é", "0", strings.Repeat("😀", 9999)} {
		page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, "", 10)
		if err != nil || page.Data == nil || len(page.Data) != 0 || page.NextCursor != nil {
			t.Fatal("exact lookup converted an unrelated retained value", value, err)
		}
	}
}

func TestSearchUnitIdentifiersWithholdsActivityQuerySigningAndCommitFailures(t *testing.T) {
	for _, failure := range []string{"ignored activity", "source query", "signing key", "deferred commit"} {
		t.Run(failure, func(t *testing.T) {
			s, catalog, auth, token, _, _ := unitTextFixture(t)
			seedSearchUnit(t, s, "unit-z", "item-a", "SecondAsset", testPointer("SerialAlpha"), "")
			before := domainState(t, s)
			switch failure {
			case "ignored activity":
				execSQL(t, s.db, `CREATE TRIGGER unit_identifier_failure BEFORE UPDATE OF last_seen_at ON sessions BEGIN SELECT RAISE(IGNORE); END`)
			case "source query":
				execSQL(t, s.db, `ALTER TABLE item_units RENAME TO unreadable_identifier_source`)
			case "signing key":
				auth.serverSecret = nil
			case "deferred commit":
				execSQL(t, s.db, `CREATE TABLE unit_identifier_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED)`)
				execSQL(t, s.db, `CREATE TRIGGER unit_identifier_failure AFTER UPDATE OF last_seen_at ON sessions BEGIN INSERT INTO unit_identifier_guard VALUES('missing'); END`)
			}
			page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "SerialAlpha", "", 1)
			if err == nil || !reflect.ValueOf(page).IsZero() {
				t.Fatal("failed activity, query, signing or commit returned a prefix", page, err)
			}
			if failure == "source query" {
				execSQL(t, s.db, `ALTER TABLE unreadable_identifier_source RENAME TO item_units`)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestSearchUnitIdentifiersValidatesInputAndRechecksSession(t *testing.T) {
	var absent *Catalog
	if page, err := absent.SearchUnitIdentifiers(t.Context(), "", "x", "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("nil catalog returned a page", page, err)
	}
	s, catalog, _, token, _, _ := unitTextFixture(t)
	for _, value := range []string{"", string([]byte{0xff}), strings.Repeat("😀", 10001)} {
		if page, err := catalog.SearchUnitIdentifiers(t.Context(), token, value, "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid exact value returned a page", page, err)
		}
	}
	for _, limit := range []int{-1, 0, 101} {
		if page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "AssetA", "", limit); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid limit returned a page", page, err)
		}
	}
	if page, err := catalog.SearchUnitIdentifiers(nil, token, "AssetA", "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("nil context returned a page", page, err)
	}
	if page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "AssetA", strings.Repeat("x", 2049), 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("oversized cursor returned a page", page, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := catalog.SearchUnitIdentifiers(ctx, token, "AssetA", "", 1); !errors.Is(err, context.Canceled) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("cancelled lookup returned a page", page, err)
	}
	if page, err := catalog.SearchUnitIdentifiers(t.Context(), "bad-session", "AssetA", "", 1); !errors.Is(err, ErrAuthentication) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("invalid session returned a page", page, err)
	}
	execSQL(t, s.db, `CREATE TRIGGER unit_identifier_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE item_units SET asset_code='AfterActivity' WHERE id='unit-a'; END`)
	page, err := catalog.SearchUnitIdentifiers(t.Context(), token, "AfterActivity", "", 1)
	if err != nil || len(page.Data) != 1 || page.Data[0].Unit.AssetCode != "AfterActivity" {
		t.Fatal("identifier source predated its session activity write", page, err)
	}
	execSQL(t, s.db, "DROP TRIGGER unit_identifier_activity")
	execSQL(t, s.db, `CREATE TRIGGER unit_identifier_revoke AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id; END`)
	before := domainState(t, s)
	if page, err = catalog.SearchUnitIdentifiers(t.Context(), token, "AfterActivity", "", 1); !errors.Is(err, ErrAuthentication) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("revoked session returned a page", page, err)
	}
	requireDomainState(t, s, before)
}
