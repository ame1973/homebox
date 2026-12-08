package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func seedOwnedIdentity(t *testing.T, s *Store, kind, owner, id, label string) {
	t.Helper()
	switch kind {
	case "barcode":
		execSQL(t, s.db, `INSERT INTO item_barcodes(id,item_id,symbology,raw_value,normalized_value,created_at) VALUES(?,?,'OTHER',?,?,'2026')`, id, owner, label, label)
	case "alias":
		execSQL(t, s.db, `INSERT INTO item_aliases(id,item_id,alias,created_at) VALUES(?,?,?,'2026')`, id, owner, label)
	case "attribute":
		execSQL(t, s.db, `INSERT INTO item_attributes(id,item_id,attribute_key,attribute_value,created_at) VALUES(?,?,?,?,'2026')`, id, owner, label, label)
	case "tag":
		execSQL(t, s.db, `INSERT INTO tags(id,name) VALUES(?,?)`, id, label)
		execSQL(t, s.db, `INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)`, owner, id)
		execSQL(t, s.db, `INSERT INTO projection_revisions SELECT 'item_tag',json_array(?,?),1`, owner, id)
	default:
		t.Fatal("unknown collection")
	}
	execSQL(t, s.db, `INSERT INTO projection_revisions VALUES(?,?,1)`, kind, id)
}

func moveOwnedEmptyIdentity(t *testing.T, s *Store, kind, from, to string) {
	t.Helper()
	switch kind {
	case "barcode", "alias", "attribute":
		table := map[string]string{"barcode": "item_barcodes", "alias": "item_aliases", "attribute": "item_attributes"}[kind]
		execSQL(t, s.db, "UPDATE "+table+" SET item_id=? WHERE item_id=? AND id=''", to, from)
	case "tag":
		execSQL(t, s.db, `UPDATE item_tags SET item_id=? WHERE item_id=? AND tag_id=''`, to, from)
		execSQL(t, s.db, `DELETE FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=json_array(?,?)`, from, "")
		execSQL(t, s.db, `INSERT INTO projection_revisions SELECT 'item_tag',json_array(?,?),1`, to, "")
	default:
		t.Fatal("unknown collection")
	}
}

func TestCatalogOwnedFirstPagesWithholdEmptyIdentityWithinOwner(t *testing.T) {
	for _, kind := range []string{"barcode", "alias", "attribute", "tag"} {
		t.Run(kind, func(t *testing.T) {
			s, catalog, _, token := catalogFixture(t)
			owner := createCatalogItem(t, catalog, token, ItemCreate{Name: "Owner"})
			other := createCatalogItem(t, catalog, token, ItemCreate{Name: "Other owner"})
			seedOwnedIdentity(t, s, kind, other.ID, "", "Invalid identity")
			seedOwnedIdentity(t, s, kind, owner.ID, "\x00valid", "First retained identity")
			seedOwnedIdentity(t, s, kind, owner.ID, "z", "Last retained identity")

			first, err := readOwnedPage(t, t.Context(), catalog, kind, token, owner.ID, "", 1)
			if err != nil || len(first.Data) != 1 || wireID(t, first.Data[0]) != "\x00valid" || first.NextCursor == nil {
				t.Fatal("an invalid row belonging to another owner changed this first page", first, err)
			}
			before := domainState(t, s)
			if page, err := readOwnedPage(t, t.Context(), catalog, kind, token, other.ID, "", 1); !errors.Is(err, ErrDomainState) {
				t.Errorf("empty first identity in its own scope returned a page: %v %v", page, err)
			} else {
				requireDomainState(t, s, before)
			}

			moveOwnedEmptyIdentity(t, s, kind, other.ID, owner.ID)
			before = domainState(t, s)
			for _, limit := range []int{1, 100} {
				if page, err := readOwnedPage(t, t.Context(), catalog, kind, token, owner.ID, "", limit); !errors.Is(err, ErrDomainState) {
					t.Errorf("empty first identity was silently omitted for limit %d: %v %v", limit, page, err)
				} else {
					requireDomainState(t, s, before)
				}
			}
			// A live continuation remains scoped after its last identity; it is not
			// a fresh source-integrity scan of rows before that position.
			next, err := readOwnedPage(t, t.Context(), catalog, kind, token, owner.ID, *first.NextCursor, 1)
			if err != nil || len(next.Data) != 1 || wireID(t, next.Data[0]) != "z" || next.NextCursor != nil {
				t.Fatal("an earlier invalid row changed live continuation semantics", next, err)
			}
		})
	}
}

func TestCatalogOwnedIdentityPagesUseOrderedIndexes(t *testing.T) {
	s, _, _, _ := catalogFixture(t)
	for _, plan := range []struct {
		kind, query, index string
		ordered            bool
	}{
		{"barcode", barcodeSelect + " WHERE b.item_id=?", "idx_barcodes_item_id", true},
		{"alias", aliasSelect + " WHERE a.item_id=?", "idx_aliases_item_id", true},
		{"attribute", attributeSelect + " WHERE a.item_id=?", "idx_attributes_item_id", true},
		// The existing Tag join may sort; only its owner lookup is asserted here.
		{"tag", tagSelect + " JOIN item_tags l ON l.tag_id=t.id WHERE l.item_id=?", "SEARCH l USING PRIMARY KEY", false},
	} {
		for _, continuation := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/continuation=%t", plan.kind, continuation), func(t *testing.T) {
				column := map[string]string{"barcode": "b.id", "alias": "a.id", "attribute": "a.id", "tag": "t.id"}[plan.kind]
				statement := plan.query
				args := []any{"owner"}
				if continuation {
					statement += " AND " + column + ">?"
					args = append(args, "last")
				}
				statement += " ORDER BY " + column + " LIMIT ?"
				args = append(args, 51)
				rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+statement, args...)
				if err != nil {
					t.Fatal(err)
				}
				var details []string
				for rows.Next() {
					var id, parent, unused int
					var detail string
					if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
						_ = rows.Close()
						t.Fatal(err)
					}
					details = append(details, detail)
				}
				if err = errors.Join(rows.Err(), rows.Close()); err != nil {
					t.Fatal(err)
				}
				joined := strings.Join(details, " ")
				if !strings.Contains(joined, plan.index) || plan.ordered && strings.Contains(joined, "USE TEMP B-TREE") {
					t.Fatal("owned page lost its expected owner lookup or ordered index", joined)
				}
			})
		}
	}
}
