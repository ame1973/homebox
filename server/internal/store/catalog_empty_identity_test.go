package store

import (
	"errors"
	"reflect"
	"testing"
)

func TestCatalogFirstPageWithholdsEmptySourceIdentity(t *testing.T) {
	s, catalog, _, token := catalogFixture(t)
	seedUnmaterializedCatalogItem(t, s, "", "Corrupt first")
	seedUnmaterializedCatalogItem(t, s, "\x00valid", "Visible")
	seedUnmaterializedCatalogItem(t, s, "a", "Visible")
	before := domainState(t, s)
	for _, filters := range []ItemFilters{{}, {Status: "active"}, {Query: "visible"}} {
		page, err := catalog.Page(t.Context(), token, "", 1, filters)
		if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("filtered page silently skipped an invalid first Item", page, err)
		}
		requireDomainState(t, s, before)
	}
	if page, err := catalog.List(t.Context(), token, "", 1); !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextID != "" {
		t.Fatal("internal page silently skipped an invalid first Item", page, err)
	}
	requireDomainState(t, s, before)
	// An explicit continuation is scoped after its last valid identity; it is not
	// a full source-integrity scan of rows preceding that position.
	if page, err := catalog.List(t.Context(), token, "\x00valid", 1); err != nil || len(page.Data) != 1 || page.Data[0].ID != "a" {
		t.Fatal("an unrelated prior invalid row changed continuation semantics", page, err)
	}
	execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item' AND entity_id=''")
	execSQL(t, s.db, "DELETE FROM items WHERE id=''")
	first, err := catalog.Page(t.Context(), token, "", 1, ItemFilters{})
	if err != nil || len(first.Data) != 1 || first.Data[0].ID != "\x00valid" || first.NextCursor == nil {
		t.Fatal("a valid NUL identity was confused with an empty source", first, err)
	}
	second, err := catalog.Page(t.Context(), token, *first.NextCursor, 1, ItemFilters{})
	if err != nil || len(second.Data) != 1 || second.Data[0].ID != "a" || second.NextCursor != nil {
		t.Fatal("normal continuation lost a valid source", second, err)
	}
}

func TestBarcodeSearchFirstPageWithholdsEmptyMatchingIdentity(t *testing.T) {
	s, catalog, _, token := catalogFixture(t)
	seedBarcodeSearch(t, s, []string{"", "\x00valid", "a"}, "shared")
	before := domainState(t, s)
	for _, symbology := range []string{"", "EAN_13"} {
		page, err := catalog.SearchBarcodes(t.Context(), token, "shared", symbology, "", 1)
		if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("exact search silently skipped an invalid first Barcode", page, err)
		}
		requireDomainState(t, s, before)
	}
	if page, err := catalog.SearchBarcodes(t.Context(), token, "another-value", "", "", 1); err != nil || page.Matches == nil || len(page.Matches) != 0 || page.NextCursor != nil {
		t.Fatal("an unrelated invalid row poisoned a different exact-value scope", page, err)
	}
	execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='barcode' AND entity_id=''")
	execSQL(t, s.db, "DELETE FROM item_barcodes WHERE id=''")
	first, err := catalog.SearchBarcodes(t.Context(), token, "shared", "", "", 1)
	if err != nil || len(first.Matches) != 1 || first.Matches[0].BarcodeID != "\x00valid" || first.NextCursor == nil || len(*first.NextCursor) > 2048 {
		t.Fatal("a valid NUL barcode was confused with an empty identity", first, err)
	}
	next, err := catalog.SearchBarcodes(t.Context(), token, "shared", "", *first.NextCursor, 1)
	if err != nil || len(next.Matches) != 1 || next.Matches[0].BarcodeID != "a" || next.NextCursor != nil {
		t.Fatal("normal exact-value continuation failed", next, err)
	}
}
