package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestLocationFirstPageWithholdsInvalidEmptyIdentity(t *testing.T) {
	s, locations, _, token := locationFixture(t)
	for index, id := range []string{"", "\x00valid", "z"} {
		codes := []string{"EMPTY", "NUL", "LAST"}
		execSQL(t, s.db, `INSERT INTO locations(id,code,name,created_at,updated_at) VALUES(?,?,?,'2026','2026')`, id, codes[index], "Actual location")
		execSQL(t, s.db, `INSERT INTO projection_revisions VALUES('location',?,1)`, id)
	}
	before := domainState(t, s)
	if page, err := locations.Page(t.Context(), token, "", 1); !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("signed location page silently skipped an empty first identity", page, err)
	}
	requireDomainState(t, s, before)
	if page, err := locations.List(t.Context(), token, "", 1); !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextID != "" {
		t.Fatal("internal location page silently skipped an empty first identity", page, err)
	}
	requireDomainState(t, s, before)
	if page, err := locations.List(t.Context(), token, "\x00valid", 1); err != nil || len(page.Data) != 1 || page.Data[0].ID != "z" {
		t.Fatal("an earlier invalid identity changed a valid continuation", page, err)
	}
	// A logically deleted Location is outside this list's existing source scope.
	execSQL(t, s.db, `UPDATE locations SET deleted_at='2026' WHERE id=''`)
	first, err := locations.Page(t.Context(), token, "", 1)
	if err != nil || len(first.Data) != 1 || first.Data[0].ID != "\x00valid" || first.NextCursor == nil {
		t.Fatal("deleted source or valid NUL identity changed active paging", first, err)
	}
	// An invalid source reappearing before a live cursor is not part of that continuation.
	execSQL(t, s.db, `UPDATE locations SET deleted_at=NULL WHERE id=''`)
	next, err := locations.Page(t.Context(), token, *first.NextCursor, 1)
	if err != nil || len(next.Data) != 1 || next.Data[0].ID != "z" || next.NextCursor != nil {
		t.Fatal("normal location continuation failed", next, err)
	}
}

func TestMetadataIdentityPagesRetainOrderedIndexes(t *testing.T) {
	s, _, _, _ := taxonomyFixture(t)
	for _, plan := range []struct {
		statement, index string
		args             []any
	}{
		{locationSelect + " WHERE l.deleted_at IS NULL ORDER BY l.id LIMIT ?", "sqlite_autoindex_locations_1", []any{51}},
		{locationSelect + " WHERE l.deleted_at IS NULL AND l.id>? ORDER BY l.id LIMIT ?", "sqlite_autoindex_locations_1", []any{"valid", 51}},
		{categorySelect + " ORDER BY c.id LIMIT ?", "sqlite_autoindex_categories_1", []any{51}},
		{categorySelect + " WHERE c.id>? ORDER BY c.id LIMIT ?", "sqlite_autoindex_categories_1", []any{"valid", 51}},
		{tagSelect + " ORDER BY t.id LIMIT ?", "sqlite_autoindex_tags_1", []any{51}},
		{tagSelect + " WHERE t.id>? ORDER BY t.id LIMIT ?", "sqlite_autoindex_tags_1", []any{"valid", 51}},
	} {
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+plan.statement, plan.args...)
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
		if !strings.Contains(joined, plan.index) || strings.Contains(joined, "USE TEMP B-TREE") {
			t.Fatal("metadata page lost ordered identity index", joined)
		}
	}
}

func TestTaxonomyFirstPagesWithholdInvalidEmptyIdentities(t *testing.T) {
	for _, kind := range []string{"category", "tag"} {
		t.Run(kind, func(t *testing.T) {
			s, taxonomy, _, token := taxonomyFixture(t)
			for index, id := range []string{"", "\x00valid", "z"} {
				names := []string{"Invalid", "NUL", "Last"}
				if kind == "category" {
					execSQL(t, s.db, `INSERT INTO categories(id,parent_id,name) VALUES(?,NULL,?)`, id, names[index])
				} else {
					execSQL(t, s.db, `INSERT INTO tags(id,name) VALUES(?,?)`, id, names[index])
				}
				execSQL(t, s.db, `INSERT INTO projection_revisions VALUES(?,?,1)`, kind, id)
			}
			before := domainState(t, s)
			if _, err := readTaxonomyPage(t, taxonomy, kind, token, "", 1); !errors.Is(err, ErrDomainState) {
				t.Fatal("signed taxonomy page silently skipped an empty first identity", err)
			}
			requireDomainState(t, s, before)
			if kind == "category" {
				if page, err := taxonomy.ListCategories(t.Context(), token, "", 1); !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextID != "" {
					t.Fatal("internal Category page silently skipped an empty first identity", page, err)
				}
				requireDomainState(t, s, before)
				if page, err := taxonomy.ListCategories(t.Context(), token, "\x00valid", 1); err != nil || len(page.Data) != 1 || page.Data[0].ID != "z" {
					t.Fatal("an earlier invalid Category changed a valid continuation", page, err)
				}
			} else {
				if page, err := taxonomy.ListTags(t.Context(), token, "", 1); !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextID != "" {
					t.Fatal("internal Tag page silently skipped an empty first identity", page, err)
				}
				requireDomainState(t, s, before)
				if page, err := taxonomy.ListTags(t.Context(), token, "\x00valid", 1); err != nil || len(page.Data) != 1 || page.Data[0].ID != "z" {
					t.Fatal("an earlier invalid Tag changed a valid continuation", page, err)
				}
			}
			execSQL(t, s.db, `DELETE FROM projection_revisions WHERE entity_type=? AND entity_id=''`, kind)
			if kind == "category" {
				execSQL(t, s.db, `DELETE FROM categories WHERE id=''`)
			} else {
				execSQL(t, s.db, `DELETE FROM tags WHERE id=''`)
			}
			first, err := readTaxonomyPage(t, taxonomy, kind, token, "", 1)
			if err != nil || len(first.Data) != 1 || first.Data[0].ID != "\x00valid" || first.NextCursor == nil {
				t.Fatal("valid NUL identity was mistaken for empty", first, err)
			}
			if kind == "category" {
				execSQL(t, s.db, `INSERT INTO categories(id,parent_id,name) VALUES('',NULL,'Invalid')`)
			} else {
				execSQL(t, s.db, `INSERT INTO tags(id,name) VALUES('','Invalid')`)
			}
			execSQL(t, s.db, `INSERT INTO projection_revisions VALUES(?, '', 1)`, kind)
			next, err := readTaxonomyPage(t, taxonomy, kind, token, *first.NextCursor, 1)
			if err != nil || len(next.Data) != 1 || next.Data[0].ID != "z" || next.NextCursor != nil {
				t.Fatal("normal taxonomy continuation failed", next, err)
			}
		})
	}
}
