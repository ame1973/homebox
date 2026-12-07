package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestReviewDecisionRejectsLateCategoryAncestorDamage(t *testing.T) {
	for _, damage := range []struct {
		name string
		sql  func(Category, Category) string
	}{
		{"equivalent ancestor text", func(root, parent Category) string {
			parts := strings.SplitN(parent.Name, "\n", 2)
			return fmt.Sprintf("UPDATE categories SET name='%s' WHERE id='%s'; UPDATE categories SET name='%s' WHERE id='%s'",
				root.Name+"\n"+parts[0], root.ID, parts[1], parent.ID)
		}},
		{"ancestor projection", func(root, _ Category) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json='{}' WHERE entity_type='category' AND entity_id='%s'", root.ID)
		}},
		{"equivalent ancestor projection bytes", func(root, _ Category) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='category' AND entity_id='%s'", root.ID)
		}},
		{"deleted ancestor projection", func(root, _ Category) string {
			return fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='category' AND entity_id='%s'", root.ID)
		}},
		{"ancestor revision", func(root, _ Category) string {
			return fmt.Sprintf(`UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='category' AND entity_id='%s';
 UPDATE current_projections SET entity_revision=entity_revision+1 WHERE entity_type='category' AND entity_id='%s'`, root.ID, root.ID)
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Root\nFirst", nil)
			parent := createCategory(t, taxonomy, token, "Parent\nSecond", &root.ID)
			leaf := createCategory(t, taxonomy, token, "Leaf", &parent.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Category source owner", CategoryID: &leaf.ID})
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "ReviewedKeyword", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER damage_review_category AFTER UPDATE OF last_seen_at ON sessions BEGIN "+damage.sql(root, parent)+"; END")
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "review-category-damage", "review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("review accepted late category ancestor damage", damage.name, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewDecisionAllowsMissingAncestorProjectionWithoutRepair(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	root := createCategory(t, taxonomy, token, "Root", nil)
	leaf := createCategory(t, taxonomy, token, "Leaf", &root.ID)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Legacy category owner", CategoryID: &leaf.ID})
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", root.ID)
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "review-category-missing-ancestor", "review", 1,
		ReviewDecision{Action: "reject", ItemRevision: item.Revision})
	if err != nil || result.State != "rejected" {
		t.Fatal("missing ancestor projection blocked an otherwise valid review", result, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='category' AND entity_id=?", root.ID) != 0 {
		t.Fatal("review silently repaired an unrelated category projection")
	}
}

func TestReviewDecisionRejectsInvalidCategoryAncestorAuthority(t *testing.T) {
	for _, damage := range []struct {
		name string
		run  func(*testing.T, *Store, Category, Category)
	}{
		{"missing counter", func(t *testing.T, s *Store, root, _ Category) {
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", root.ID)
			execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='category' AND entity_id=?", root.ID)
		}},
		{"invalid projection", func(t *testing.T, s *Store, root, _ Category) {
			execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='category' AND entity_id=?", root.ID)
		}},
		{"cycle", func(t *testing.T, s *Store, root, leaf Category) {
			execSQL(t, s.db, "UPDATE categories SET parent_id=? WHERE id=?", leaf.ID, root.ID)
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Root", nil)
			leaf := createCategory(t, taxonomy, token, "Leaf", &root.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Category authority owner", CategoryID: &leaf.ID})
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			damage.run(t, s, root, leaf)
			before := domainState(t, s)
			if value, err := reviews.Decide(t.Context(), token, "review-invalid-category-authority", "review", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision}); !errors.Is(err, ErrDomainState) || value != (Review{}) {
				t.Fatal("invalid category authority returned a successful review", damage.name, value, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewDecisionRejectsLateProjectionInsertion(t *testing.T) {
	for _, kind := range []string{"category", "tag", "item_tag"} {
		t.Run(kind, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Retained root", nil)
			leaf := createCategory(t, taxonomy, token, "Retained leaf", &root.ID)
			tag := createTag(t, taxonomy, token, "Retained tag")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Projection owner", CategoryID: &leaf.ID})
			item, err = catalog.ReplaceTags(t.Context(), token, "review-insert-projection-setup", item.ID, item.Revision, []string{tag.ID})
			if err != nil {
				t.Fatal(err)
			}
			identity := root.ID
			if kind == "tag" {
				identity = tag.ID
			} else if kind == "item_tag" {
				identity = projectionPair(item.ID, tag.ID)
			}
			execSQL(t, s.db, "CREATE TABLE saved_review_projection AS SELECT * FROM current_projections WHERE entity_type=? AND entity_id=?", kind, identity)
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type=? AND entity_id=?", kind, identity)
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, `CREATE TRIGGER insert_review_projection AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO current_projections SELECT * FROM saved_review_projection; END`)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "review-late-projection-insertion", "review", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("review accepted a newly inserted unrelated projection", result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewDecisionPreservesExactLegacyCategoryIdentity(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Legacy category identity owner"})
	id := "\x00/家" + strings.Repeat("😀", 125)
	value := CategoryData{ID: id, Name: "Exact legacy category"}
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "INSERT INTO categories(id,parent_id,name) VALUES(?,NULL,?)", id, value.Name)
	execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('category',?,1)", id)
	execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('category',?,1,?,'2026')`, id, string(payload))
	execSQL(t, s.db, "UPDATE items SET category_id=? WHERE id=?", id, item.ID)
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=json_set(payload_json,'$.category_id',?) WHERE entity_type='item' AND entity_id=?", id, item.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "review-legacy-category-identity", "review", 1,
		ReviewDecision{Action: "reject", ItemRevision: item.Revision})
	if err != nil || result.State != "rejected" {
		t.Fatal("valid retained category identity blocked review", result, err)
	}
	current := getCatalogItem(t, catalog, token, item.ID)
	if current.CategoryID == nil || *current.CategoryID != id || !strings.Contains(projectedSearchText(t, s, "item", item.ID), value.Name) {
		t.Fatal("review changed the exact retained category identity or source")
	}
}

func TestReviewDecisionRejectsOversizedCategoryIdentity(t *testing.T) {
	for _, id := range []string{strings.Repeat("a", 129), strings.Repeat("😀", 129)} {
		t.Run(fmt.Sprintf("%d bytes", len(id)), func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Invalid category identity owner"})
			execSQL(t, s.db, "INSERT INTO categories(id,parent_id,name) VALUES(?,NULL,'Invalid')", id)
			execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('category',?,1)", id)
			execSQL(t, s.db, "UPDATE items SET category_id=? WHERE id=?", id, item.ID)
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			value, err := reviews.Decide(t.Context(), token, "review-oversized-category-identity", "review", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision})
			if err == nil || value != (Review{}) {
				t.Fatal("oversized category identity returned a successful review", value, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewDecisionHandlesDeepLegacyCategoryPath(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Deep category owner"})
	var parent *string
	for index := 0; index < 105; index++ {
		id, name := fmt.Sprintf("legacy-category-%03d", index), fmt.Sprintf("Depth-%03d", index)
		execSQL(t, s.db, "INSERT INTO categories(id,parent_id,name) VALUES(?,?,?)", id, parent, name)
		execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('category',?,1)", id)
		if index == 104 {
			payload := fmt.Sprintf(`{"id":"%s","parent_id":"%s","name":"%s"}`, id, *parent, name)
			execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('category',?,1,?,'2026')`, id, payload)
		}
		parent = &id
	}
	execSQL(t, s.db, "UPDATE items SET category_id=? WHERE id=?", *parent, item.ID)
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=json_set(payload_json,'$.category_id',?) WHERE entity_type='item' AND entity_id=?", *parent, item.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "review-deep-legacy-category", "review", 1,
		ReviewDecision{Action: "reject", ItemRevision: item.Revision})
	if err != nil || result.State != "rejected" {
		t.Fatal("review did not preserve the complete retained category path", result, err)
	}
	text := projectedSearchText(t, s, "item", item.ID)
	if !strings.Contains(text, "Depth-000") || !strings.Contains(text, "Depth-104") {
		t.Fatal("review search truncated the retained category path")
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='category'") != 1 {
		t.Fatal("review silently materialized missing ancestor projections")
	}
}
