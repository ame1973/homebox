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

func unitTextFixture(t *testing.T) (*Store, *Catalog, *Auth, string, Location, Location) {
	t.Helper()
	s, taxonomy, auth, token := taxonomyFixture(t)
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	locations, err := NewLocations(auth)
	if err != nil {
		t.Fatal(err)
	}
	root := createLocation(t, locations, token, "TEXT-ROOT", nil)
	leaf := createLocation(t, locations, token, "TEXT-LEAF", &root.ID)
	seedCatalogItem(t, taxonomy, token, "item-a", nil)
	seedCatalogItem(t, taxonomy, token, "item-b", nil)
	execSQL(t, s.db, "UPDATE items SET name='AnotherProduct' WHERE id='item-b'")
	seedSearchUnit(t, s, "unit-a", "item-a", "AssetA", testPointer("SerialAlpha"), "UnitAlphaNote")
	seedSearchUnit(t, s, "unit-b", "item-a", "AssetB", testPointer("SerialBeta"), "UnitBetaNote")
	seedSearchUnit(t, s, "unit-c", "item-b", "AssetC", nil, "OtherUnitNote")
	execSQL(t, s.db, "UPDATE item_units SET location_id=? WHERE id='unit-a'", leaf.ID)
	seedReadPurchase(t, s, PurchaseData{ID: "unit-purchase", MerchantName: "MerchantAlpha", PurchasedAt: "2026-01-01T00:00:00Z", Currency: "TWD", ReceiptNote: "ReceiptAlpha"})
	seedReadPurchaseLine(t, s, PurchaseLineData{ID: "unit-line", PurchaseID: "unit-purchase", ItemID: "item-a", ItemUnitID: testPointer("unit-a"), QuantityBase: 1, PaidMinor: 100, Note: "LineAlpha"})
	seedReadPurchase(t, s, PurchaseData{ID: "item-purchase", MerchantName: "ItemOnlyMerchant", PurchasedAt: "2026-01-01T00:00:00Z", Currency: "TWD"})
	seedReadPurchaseLine(t, s, PurchaseLineData{ID: "item-line", PurchaseID: "item-purchase", ItemID: "item-a", QuantityBase: 1, PaidMinor: 100})
	reviewed := "2026-01-01T00:00:00Z"
	seedSyncReviewSource(t, s, "item-a", "pending", "keyword", "needs_review", "PendingPrivateOCR", nil, nil, nil, nil)
	seedSyncReviewSource(t, s, "item-a", "rejected", "keyword", "rejected", "RejectedPrivateOCR", nil, &reviewed, nil, nil)
	seedSyncReviewSource(t, s, "item-a", "accepted", "keyword", "accepted", "AcceptedOCR", nil, &reviewed, nil, testPointer("AcceptedOCR"))
	seedSyncReviewSource(t, s, "item-a", "corrected", "specification", "corrected", "SupersededPrivateOCR", testPointer("CorrectedOCR"), &reviewed, nil, testPointer("CorrectedOCR"))
	publishCatalogSearch(t, taxonomy, token, "publish-unit-text-a", "item-a")
	publishCatalogSearch(t, taxonomy, token, "publish-unit-text-b", "item-b")
	root = getLocation(t, locations, token, root.ID)
	return s, catalog, auth, token, root, leaf
}

func TestSearchUnitTextUsesActualScopedApprovedSourcesAndLocationPath(t *testing.T) {
	s, catalog, _, token, root, leaf := unitTextFixture(t)
	// A disposable FTS/cache edit cannot invent, hide or authorize a match.
	execSQL(t, s.db, "UPDATE unit_search_documents SET title='PoisonedCache',reviewed_ai='PendingPrivateOCR' WHERE unit_id='unit-a'")
	before := domainState(t, s)
	for _, test := range []struct {
		query string
		ids   []string
	}{
		{"  sErIaLaLpHa  ", []string{"unit-a"}}, {"serialbeta", []string{"unit-b"}}, {"UnitAlphaNote", []string{"unit-a"}},
		{"MerchantAlpha", []string{"unit-a"}}, {"ReceiptAlpha", []string{"unit-a"}}, {"LineAlpha", []string{"unit-a"}},
		{"ManualTitle", []string{"unit-a", "unit-b"}}, {"AcceptedOCR", []string{"unit-a", "unit-b"}}, {"CorrectedOCR", []string{"unit-a", "unit-b"}},
		{"ItemOnlyMerchant", nil}, {"PendingPrivateOCR", nil}, {"RejectedPrivateOCR", nil}, {"SupersededPrivateOCR", nil}, {"PoisonedCache", nil},
	} {
		t.Run(test.query, func(t *testing.T) {
			page, err := catalog.SearchUnitText(t.Context(), token, test.query, "", 100)
			if err != nil || page.Data == nil || page.NextCursor != nil || len(page.Data) != len(test.ids) {
				t.Fatalf("invalid source page for %q: %+v, %v", test.query, page, err)
			}
			for index, id := range test.ids {
				match := page.Data[index]
				if match.Unit.ID != id || match.Unit.ItemID != match.Item.ID {
					t.Fatal("unit evidence escaped its owning Item", match)
				}
				if id == "unit-a" {
					if len(match.LocationPath) != 2 || match.LocationPath[0].ID != root.ID || match.LocationPath[1].ID != leaf.ID || match.Unit.LocationID == nil || *match.Unit.LocationID != leaf.ID {
						t.Fatal("actual root-to-leaf location path was lost", match)
					}
				} else if match.LocationPath == nil || len(match.LocationPath) != 0 || match.Unit.LocationID != nil {
					t.Fatal("unlocated unit gained a fictional path", match)
				}
			}
			encoded, err := json.Marshal(page)
			if err != nil || strings.Contains(string(encoded), "PendingPrivateOCR") || strings.Contains(string(encoded), "RejectedPrivateOCR") || strings.Contains(string(encoded), "SupersededPrivateOCR") {
				t.Fatal("private candidate text escaped into a result", err)
			}
		})
	}
	for table, value := range domainState(t, s) {
		if table != "sessions" && value != before[table] {
			t.Fatal("search changed source, cache or projection", table)
		}
	}
}

func TestSearchUnitTextKeepsDisposedAndArchivedSourceVisible(t *testing.T) {
	s, catalog, _, token, root, leaf := unitTextFixture(t)
	execSQL(t, s.db, "UPDATE items SET status='archived' WHERE id='item-a'")
	execSQL(t, s.db, "UPDATE item_units SET status='disposed' WHERE id='unit-a'")
	page, err := catalog.SearchUnitText(t.Context(), token, "SerialAlpha", "", 10)
	if err != nil || len(page.Data) != 1 || page.Data[0].Item.Status != "archived" || page.Data[0].Unit.Status != "disposed" ||
		len(page.Data[0].LocationPath) != 2 || page.Data[0].LocationPath[0].ID != root.ID || page.Data[0].LocationPath[1].ID != leaf.ID {
		t.Fatal("retained status or last location was hidden or changed", page, err)
	}
}

func TestSearchUnitTextPreservesExactUnicodeAndLiteralCharacters(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	seedCatalogItem(t, taxonomy, token, "item", nil)
	seedSearchUnit(t, s, "unit", "item", "LiteralAsset", nil, "Before\x00é\r\n50%_done 收納")
	for _, query := range []string{"\x00é", "50%_done", "%_", "É", "納"} {
		page, err := catalog.SearchUnitText(t.Context(), token, query, "", 100)
		if err != nil || len(page.Data) != 1 || page.Data[0].Unit.Notes != "Before\x00é\r\n50%_done 收納" {
			t.Fatal("literal search changed stored Unicode or control text", query, page, err)
		}
	}
	for _, query := range []string{"é", "50xxdone", "missing%_"} {
		page, err := catalog.SearchUnitText(t.Context(), token, query, "", 100)
		if err != nil || page.Data == nil || len(page.Data) != 0 {
			t.Fatal("search normalized Unicode or interpreted SQL wildcards", query, page, err)
		}
	}
}

func TestSearchUnitTextPagesExactIdentitiesAndScopes(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	seedCatalogItem(t, taxonomy, token, "item", nil)
	ids := []string{strings.Repeat("\x00", 128), "\x00unit\r\n", "a/b\\", "家😀", strings.Repeat("😀", 128)}
	for i := 0; i < 205; i++ {
		ids = append(ids, fmt.Sprintf("unit-%03d", i))
	}
	for index, id := range ids {
		notes := ""
		if strings.HasPrefix(id, "unit-") && id >= "unit-200" {
			notes = "LateNeedle"
		}
		seedSearchUnit(t, s, id, "item", fmt.Sprintf("SharedAsset-%03d", index), nil, notes)
	}
	first, err := catalog.SearchUnitText(t.Context(), token, "sharedasset", "", 1)
	if err != nil || len(first.Data) != 1 || first.Data[0].Unit.ID != strings.Repeat("\x00", 128) || first.NextCursor == nil {
		t.Fatal("first page lost an exact control identity", first, err)
	}
	second, err := catalog.SearchUnitText(t.Context(), token, " SharedAsset ", *first.NextCursor, 1)
	if err != nil || len(second.Data) != 1 || second.Data[0].Unit.ID != "\x00unit\r\n" {
		t.Fatal("normalized query scope or exact cursor changed", second, err)
	}
	parts := strings.Split(*first.NextCursor, ".")
	if len(parts) != 2 {
		t.Fatal("invalid cursor envelope")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || strings.Contains(string(body), "sharedasset") || strings.Contains(string(body), token) {
		t.Fatal("cursor leaked the query or credential", err)
	}
	var scope metadataCursor
	if err := json.Unmarshal(body, &scope); err != nil {
		t.Fatal(err)
	}
	scope.AdminID = "different-principal"
	foreign, err := encodeMetadataCursor(auth, "unit-approved-text-cursor-v1:"+authDigest("sharedasset"), scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query, cursor string
		limit         int
	}{{"different", *first.NextCursor, 1}, {"sharedasset", *first.NextCursor, 2}, {"sharedasset", *first.NextCursor + "x", 1}, {"sharedasset", "unsigned", 1}, {"sharedasset", foreign, 1}} {
		page, err := catalog.SearchUnitText(t.Context(), token, test.query, test.cursor, test.limit)
		if !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid or differently scoped cursor returned a prefix", page, err)
		}
	}
	count, cursor := 0, ""
	for {
		page, err := catalog.SearchUnitText(t.Context(), token, "sharedasset", cursor, 50)
		if err != nil || page.Data == nil || len(page.Data) == 0 || len(page.Data) > 50 {
			t.Fatal("valid page failed", page, err)
		}
		count += len(page.Data)
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if count != len(ids) {
		t.Fatal("page traversal lost independent Unit identities", count, len(ids))
	}
	var late []string
	cursor = ""
	for {
		page, err := catalog.SearchUnitText(t.Context(), token, "LateNeedle", cursor, 2)
		if err != nil || page.Data == nil {
			t.Fatal("search failed before late matches", page, err)
		}
		for _, match := range page.Data {
			late = append(late, match.Unit.ID)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if !reflect.DeepEqual(late, []string{"unit-200", "unit-201", "unit-202", "unit-203", "unit-204"}) {
		t.Fatal("search sliced raw candidate pages before applying its filter", late)
	}
	base := auth.now()
	auth.now = func() time.Time { return base.Add(metadataCursorLifetime) }
	if page, err := catalog.SearchUnitText(t.Context(), token, "sharedasset", *first.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("expired cursor returned a page", page, err)
	}
	auth.now = func() time.Time { return base }
	if _, err := auth.Logout(t.Context(), token, "unit-text-logout"); err != nil {
		t.Fatal(err)
	}
	_, token = login(t, auth)
	if page, err := catalog.SearchUnitText(t.Context(), token, "sharedasset", *first.NextCursor, 1); err != nil || len(page.Data) != 1 || page.Data[0].Unit.ID != "\x00unit\r\n" {
		t.Fatal("fresh session of the same principal could not continue", page, err)
	}
	execSQL(t, s.db, "UPDATE sync_state SET dataset_epoch='unit-text-restored-epoch'")
	_, token = login(t, auth)
	if page, err := catalog.SearchUnitText(t.Context(), token, "sharedasset", *first.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("cursor crossed the dataset epoch", page, err)
	}
}

func TestSearchUnitTextWithholdsBadSourceAndLookaheadWithoutRepair(t *testing.T) {
	s, catalog, _, token, _, _ := unitTextFixture(t)
	identity := projectionPair("unit", "unit-b")
	original := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", identity)
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=json_set(payload_json,'$.approved_text','PendingPrivateOCR') WHERE entity_type='search_doc' AND entity_id=?", identity)
	before := domainState(t, s)
	for _, query := range []string{"ManualTitle", "PendingPrivateOCR"} {
		page, err := catalog.SearchUnitText(t.Context(), token, query, "", 1)
		if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("poisoned current search or lookahead returned a prefix", page, err)
		}
	}
	requireDomainState(t, s, before)
	for _, payload := range []string{
		`{"entity_type":"unit","entity_id":"unit-b","approved_text":"x","approved_text":"x"}`,
		`{"entity_type":"unit","entity_id":"different","approved_text":"x"}`,
		`{"entity_type":"unit","entity_id":"unit-b","approved_text":"\ud800"}`,
	} {
		execSQL(t, s.db, "UPDATE current_projections SET payload_json=? WHERE entity_type='search_doc' AND entity_id=?", payload, identity)
		before = domainState(t, s)
		if page, err := catalog.SearchUnitText(t.Context(), token, "ManualTitle", "", 1); !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("malformed current search returned a partial prefix", page, err)
		}
		requireDomainState(t, s, before)
	}
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=? WHERE entity_type='search_doc' AND entity_id=?", original, identity)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", identity)
	before = domainState(t, s)
	page, err := catalog.SearchUnitText(t.Context(), token, "SerialBeta", "", 100)
	if err != nil || len(page.Data) != 1 || page.Data[0].Unit.ID != "unit-b" {
		t.Fatal("missing derived projection prevented source-only search", page, err)
	}
	for table, value := range domainState(t, s) {
		if table != "sessions" && value != before[table] {
			t.Fatal("source-only search repaired a missing projection", table)
		}
	}
	seedSearchUnit(t, s, "", "item-a", "BrokenIdentity", nil, "")
	before = domainState(t, s)
	if page, err = catalog.SearchUnitText(t.Context(), token, "ManualTitle", "", 1); !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("an invalid empty first Unit identity was silently skipped", page, err)
	}
	requireDomainState(t, s, before)
}

func TestSearchUnitTextRejectsBrokenLocationAndUnitAuthority(t *testing.T) {
	s, catalog, _, token, root, leaf := unitTextFixture(t)
	for _, test := range []struct {
		name, damage, repair   string
		damageArgs, repairArgs []any
	}{
		{"missing unit counter", "DELETE FROM projection_revisions WHERE entity_type='unit' AND entity_id='unit-b'", "INSERT INTO projection_revisions VALUES('unit','unit-b',1)", nil, nil},
		{"deleted location", "UPDATE locations SET deleted_at='2026' WHERE id=?", "UPDATE locations SET deleted_at=NULL WHERE id=?", []any{leaf.ID}, []any{leaf.ID}},
		{"cyclic ancestor path", "UPDATE locations SET parent_id=? WHERE id=?", "UPDATE locations SET parent_id=NULL WHERE id=?", []any{leaf.ID, root.ID}, []any{root.ID}},
		{"changed unit source", "UPDATE item_units SET serial_number='DifferentSerial' WHERE id='unit-b'", "UPDATE item_units SET serial_number='SerialBeta' WHERE id='unit-b'", nil, nil},
		{"incorrect owner tracking", "UPDATE items SET tracking_mode='quantity' WHERE id='item-a'", "UPDATE items SET tracking_mode='individual' WHERE id='item-a'", nil, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			execSQL(t, s.db, test.damage, test.damageArgs...)
			defer execSQL(t, s.db, test.repair, test.repairArgs...)
			before := domainState(t, s)
			page, err := catalog.SearchUnitText(t.Context(), token, "ManualTitle", "", 1)
			if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
				t.Fatal("damaged source or matching lookahead returned a partial result", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestSearchUnitTextReadsLocationAfterSessionActivity(t *testing.T) {
	s, catalog, _, token, root, leaf := unitTextFixture(t)
	statement := fmt.Sprintf(`CREATE TRIGGER unit_text_location_activity AFTER UPDATE OF last_seen_at ON sessions
 BEGIN UPDATE locations SET name='AfterActivity' WHERE id='%s'; END`, leaf.ID)
	execSQL(t, s.db, statement)
	page, err := catalog.SearchUnitText(t.Context(), token, "SerialAlpha", "", 1)
	if err != nil || len(page.Data) != 1 || len(page.Data[0].LocationPath) != 2 ||
		page.Data[0].LocationPath[0].ID != root.ID || page.Data[0].LocationPath[1].Name != "AfterActivity" {
		t.Fatal("location path predates the session activity write", page, err)
	}
}

func TestSearchUnitTextWithholdsLateSourceAndCommitFailures(t *testing.T) {
	s, catalog, _, token, _, _ := unitTextFixture(t)
	for _, test := range []struct {
		name, setup, trigger string
		want                 error
	}{
		{"source changes after activity", "", `AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE item_units SET notes='DifferentUnitNotes' WHERE id='unit-b'; END`, ErrDomainState},
		{"ignored activity", "", `BEFORE UPDATE OF last_seen_at ON sessions BEGIN SELECT RAISE(IGNORE); END`, ErrDomainState},
		{"deferred commit", `CREATE TABLE unit_text_commit_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED)`, `AFTER UPDATE OF last_seen_at ON sessions BEGIN INSERT INTO unit_text_commit_guard VALUES('missing'); END`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.setup != "" {
				execSQL(t, s.db, test.setup)
			}
			execSQL(t, s.db, "CREATE TRIGGER unit_text_failure "+test.trigger)
			before := domainState(t, s)
			page, err := catalog.SearchUnitText(t.Context(), token, "ManualTitle", "", 1)
			if err == nil || test.want != nil && !errors.Is(err, test.want) || !reflect.ValueOf(page).IsZero() {
				t.Fatal("late source or commit failure returned a prefix", page, err)
			}
			requireDomainState(t, s, before)
			execSQL(t, s.db, "DROP TRIGGER unit_text_failure")
		})
	}
}

func TestSearchUnitTextChecksInputSessionAndActivityBeforeReading(t *testing.T) {
	var absent *Catalog
	if page, err := absent.SearchUnitText(t.Context(), "", "term", "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("a nil service returned a page", page, err)
	}
	s, catalog, _, token := catalogFixture(t)
	taxonomy, err := NewTaxonomy(catalog.auth)
	if err != nil {
		t.Fatal(err)
	}
	seedCatalogItem(t, taxonomy, token, "item", nil)
	seedSearchUnit(t, s, "unit", "item", "ActualCode", nil, "before")
	for _, query := range []string{"", " \n ", string([]byte{0xff}), strings.Repeat("😀", 501)} {
		if page, err := catalog.SearchUnitText(t.Context(), token, query, "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid query returned a prefix", page, err)
		}
	}
	for _, limit := range []int{0, -1, 101} {
		if page, err := catalog.SearchUnitText(t.Context(), token, "ActualCode", "", limit); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid limit returned a page", page, err)
		}
	}
	if page, err := catalog.SearchUnitText(nil, token, "ActualCode", "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("a nil context returned a page", page, err)
	}
	if page, err := catalog.SearchUnitText(t.Context(), token, "ActualCode", strings.Repeat("x", 2049), 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("an oversized cursor returned a page", page, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := catalog.SearchUnitText(ctx, token, "ActualCode", "", 1); !errors.Is(err, context.Canceled) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("cancelled search returned a page", page, err)
	}
	if page, err := catalog.SearchUnitText(t.Context(), "not-a-session", "ActualCode", "", 1); !errors.Is(err, ErrAuthentication) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("a missing session returned a page", page, err)
	}
	execSQL(t, s.db, `CREATE TRIGGER unit_text_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE item_units SET notes='changed-after-activity' WHERE id='unit'; END`)
	page, err := catalog.SearchUnitText(t.Context(), token, "changed-after-activity", "", 1)
	if err != nil || len(page.Data) != 1 || page.Data[0].Unit.Notes != "changed-after-activity" {
		t.Fatal("search used source older than its own session activity write", page, err)
	}
	execSQL(t, s.db, "DROP TRIGGER unit_text_activity")
	execSQL(t, s.db, `CREATE TRIGGER unit_text_revoke AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id; END`)
	before := domainState(t, s)
	if page, err = catalog.SearchUnitText(t.Context(), token, "ActualCode", "", 1); !errors.Is(err, ErrAuthentication) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("late revoked session returned a page", page, err)
	}
	requireDomainState(t, s, before)
}
