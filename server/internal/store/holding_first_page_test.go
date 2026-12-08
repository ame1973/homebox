package store

import (
	"errors"
	"strings"
	"testing"
)

func TestHoldingFirstUnitPageValidatesEmptyIdentityWithinItsOwner(t *testing.T) {
	fixture, inventory := inventoryFixture(t)
	other := createCatalogItem(t, fixture.catalog, fixture.token, ItemCreate{Name: "Other individual owner"})
	seedReadUnit(t, fixture, "\x00valid", "stored")
	seedReadUnit(t, fixture, "z", "disposed")
	execSQL(t, fixture.store.db, `INSERT INTO item_units(id,item_id,asset_code,created_at,updated_at) VALUES('',?,'invalid-empty-unit','2026','2026')`, other.ID)
	execSQL(t, fixture.store.db, `INSERT INTO projection_revisions VALUES('unit','',1)`)

	first, err := inventory.PageUnits(t.Context(), fixture.token, fixture.individual.ID, "", 1)
	if err != nil || len(first.Data) != 1 || first.Data[0].ID != "\x00valid" || first.NextCursor == nil {
		t.Fatal("an unrelated invalid Unit changed a valid NUL first page", first, err)
	}
	before := domainState(t, fixture.store)
	if page, err := inventory.PageUnits(t.Context(), fixture.token, other.ID, "", 1); !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextCursor != nil {
		t.Fatal("the owner's invalid empty Unit produced a page", page, err)
	}
	requireDomainState(t, fixture.store, before)

	execSQL(t, fixture.store.db, `UPDATE item_units SET item_id=? WHERE id=''`, fixture.individual.ID)
	before = domainState(t, fixture.store)
	for _, size := range []int{1, 50, 100} {
		if page, err := inventory.PageUnits(t.Context(), fixture.token, fixture.individual.ID, "", size); !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextCursor != nil {
			t.Errorf("the invalid first Unit was omitted for size %d: %v %v", size, page, err)
		}
		requireDomainState(t, fixture.store, before)
	}
	next, err := inventory.PageUnits(t.Context(), fixture.token, fixture.individual.ID, *first.NextCursor, 1)
	if err != nil || len(next.Data) != 1 || next.Data[0].ID != fixture.unit.ID || next.NextCursor == nil {
		t.Fatal("live continuation rescanned a preceding invalid Unit", next, err)
	}
}

func TestHoldingFirstStockPageValidatesEmptyCompositeIdentity(t *testing.T) {
	fixture, inventory := inventoryFixture(t)
	seedReadStock(t, fixture, fixture.quantity.ID, "\x00valid", 0)
	first, err := inventory.PageStock(t.Context(), fixture.token, "", 1, StockFilters{})
	if err != nil || len(first.Data) != 1 || first.Data[0].LocationID != "\x00valid" || first.NextCursor == nil {
		t.Fatal("valid NUL stock identity did not form the first page", first, err)
	}

	// The original schema accepts these retained keys; use actual owner and
	// composite counters so the invalid identities are the failing boundary.
	seedUnmaterializedCatalogItem(t, fixture.store, "", "Invalid item")
	execSQL(t, fixture.store.db, `UPDATE items SET tracking_mode='quantity',unit_code='kg',base_unit='g',scale_factor=1000 WHERE id=''`)
	execSQL(t, fixture.store.db, `INSERT INTO locations(id,code,name,created_at,updated_at) VALUES('','EMPTY-STOCK-PLACE','Invalid location','2026','2026')`)
	execSQL(t, fixture.store.db, `INSERT INTO stock_balances VALUES('','',1,'2026')`)
	execSQL(t, fixture.store.db, `INSERT INTO projection_revisions SELECT 'stock',json_array('',''),1`)
	before := domainState(t, fixture.store)
	for _, filters := range []StockFilters{{}, {Status: "active"}} {
		for _, size := range []int{1, 50, 100} {
			page, err := inventory.PageStock(t.Context(), fixture.token, "", size, filters)
			if !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextCursor != nil {
				t.Errorf("the invalid first Stock tuple was omitted for size %d and filters %+v: %v %v", size, filters, page, err)
			}
			requireDomainState(t, fixture.store, before)
		}
	}
	selected, err := inventory.PageStock(t.Context(), fixture.token, "", 1, StockFilters{ItemID: fixture.quantity.ID})
	if err != nil || len(selected.Data) != 1 || selected.Data[0].LocationID != "\x00valid" || selected.NextCursor == nil {
		t.Fatal("the exact Item filter scanned another owner's invalid Stock", selected, err)
	}
	archived, err := inventory.PageStock(t.Context(), fixture.token, "", 1, StockFilters{Status: "archived"})
	if err != nil || len(archived.Data) != 0 || archived.NextCursor != nil {
		t.Fatal("the status filter scanned an unrelated active Stock", archived, err)
	}
	next, err := inventory.PageStock(t.Context(), fixture.token, *first.NextCursor, 1, StockFilters{})
	if err != nil || len(next.Data) != 1 || next.Data[0].LocationID != "source" || next.NextCursor == nil {
		t.Fatal("live continuation rescanned a preceding invalid Stock tuple", next, err)
	}
}

func TestHoldingFirstStockPageValidatesEachEmptyIdentityComponent(t *testing.T) {
	for _, empty := range []string{"item", "location"} {
		t.Run(empty, func(t *testing.T) {
			fixture, inventory := inventoryFixture(t)
			itemID, locationID := fixture.quantity.ID, "root"
			filters := StockFilters{LocationID: locationID, Scope: "direct"}
			if empty == "item" {
				itemID = ""
				seedUnmaterializedCatalogItem(t, fixture.store, itemID, "Invalid item")
				execSQL(t, fixture.store.db, `UPDATE items SET tracking_mode='quantity' WHERE id=''`)
			} else {
				locationID = ""
				filters = StockFilters{ItemID: itemID}
				execSQL(t, fixture.store.db, `INSERT INTO locations(id,code,name,created_at,updated_at) VALUES('','EMPTY-PLACE','Invalid location','2026','2026')`)
			}
			execSQL(t, fixture.store.db, `INSERT INTO stock_balances VALUES(?,?,1,'2026')`, itemID, locationID)
			execSQL(t, fixture.store.db, `INSERT INTO projection_revisions SELECT 'stock',json_array(?,?),1`, itemID, locationID)
			before := domainState(t, fixture.store)
			for _, scope := range []StockFilters{{}, filters} {
				page, err := inventory.PageStock(t.Context(), fixture.token, "", 1, scope)
				if !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextCursor != nil {
					t.Fatalf("empty %s was omitted or leaked a prefix: %v %v", empty, page, err)
				}
				requireDomainState(t, fixture.store, before)
			}
		})
	}
}

func TestHoldingFirstAndContinuationPagePlansUseOrderedIndexes(t *testing.T) {
	fixture, _ := inventoryFixture(t)
	for _, test := range []struct {
		name, query, lookup string
		args                []any
	}{
		{"unit/first", unitSelect + " WHERE u.item_id=? ORDER BY u.id LIMIT ?", "idx_units_item_id", []any{fixture.individual.ID, 51}},
		{"unit/continuation", unitSelect + " WHERE u.item_id=? AND u.id>? ORDER BY u.id LIMIT ?", "idx_units_item_id", []any{fixture.individual.ID, "last", 51}},
		{"stock/first", itemFilterCTEs + stockSelect + " WHERE 1=1 ORDER BY b.item_id,b.location_id", "SCAN b", []any{"", ""}},
		{"stock/continuation", itemFilterCTEs + stockSelect + " WHERE 1=1 AND (b.item_id,b.location_id)>(?,?) ORDER BY b.item_id,b.location_id", "SEARCH b USING PRIMARY KEY", []any{"", "", "item", "location"}},
		{"stock-item/first", itemFilterCTEs + stockSelect + " WHERE 1=1 AND b.item_id=? ORDER BY b.item_id,b.location_id", "SEARCH b USING PRIMARY KEY", []any{"", "", fixture.quantity.ID}},
		{"stock-item/continuation", itemFilterCTEs + stockSelect + " WHERE 1=1 AND (b.item_id,b.location_id)>(?,?) AND b.item_id=? ORDER BY b.item_id,b.location_id", "SEARCH b USING PRIMARY KEY", []any{"", "", "item", "location", fixture.quantity.ID}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows, err := fixture.store.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+test.query, test.args...)
			if err != nil {
				t.Fatal(err)
			}
			var details []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					_ = rows.Close()
					t.Fatal(err)
				}
				details = append(details, detail)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(details, " ")
			if !strings.Contains(joined, test.lookup) || strings.Contains(joined, "USE TEMP B-TREE") {
				t.Fatalf("ordered holding lookup changed: %s", joined)
			}
		})
	}
}
