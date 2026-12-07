package store

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestReviewDecisionRejectsEquivalentTagMembershipSubstitution(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	first := createTag(t, taxonomy, token, "AlphaReviewTag")
	second := createTag(t, taxonomy, token, "BetaReviewTag")
	if first.ID > second.ID {
		first, second = second, first
	}
	combined := createTag(t, taxonomy, token, first.Name+"\n"+second.Name)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Membership owner"})
	item, err = catalog.ReplaceTags(t.Context(), token, "review-tag-initial-membership", item.ID, item.Revision, []string{first.ID, second.ID})
	if err != nil {
		t.Fatal(err)
	}
	if text := projectedSearchText(t, s, "item", item.ID); !strings.Contains(text, first.Name+"\n"+second.Name) {
		t.Fatal("fixture did not materialize the ordered original tag text", text)
	}
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "ReviewedKeyword", nil, nil, nil, nil)
	trigger := fmt.Sprintf(`CREATE TRIGGER replace_review_tags AFTER UPDATE OF last_seen_at ON sessions BEGIN
 DELETE FROM item_tags WHERE item_id='%s';
 INSERT INTO item_tags(item_id,tag_id) VALUES('%s','%s');
 END`, item.ID, item.ID, combined.ID)
	execSQL(t, s.db, trigger)
	before := domainState(t, s)
	result, err := reviews.Decide(t.Context(), token, "review-tag-substitution", "review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision})
	if !errors.Is(err, ErrDomainState) || result != (Review{}) {
		t.Fatal("review accepted a different membership with equivalent searchable text", result, err)
	}
	requireDomainState(t, s, before)
}

func TestReviewDecisionAllowsMissingTagProjectionsWithoutRepair(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Retained review tag")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Legacy tag owner"})
	item, err = catalog.ReplaceTags(t.Context(), token, "review-tag-missing-current-setup", item.ID, item.Revision, []string{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	linkID := projectionPair(item.ID, tag.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", tag.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", linkID)
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "review-tag-missing-current", "review", 1,
		ReviewDecision{Action: "reject", ItemRevision: item.Revision})
	if err != nil || result.State != "rejected" {
		t.Fatal("missing derived tag projections blocked an otherwise valid review", result, err)
	}
	for _, target := range []struct{ kind, id string }{{"tag", tag.ID}, {"item_tag", linkID}} {
		if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type=? AND entity_id=?", target.kind, target.id) != 0 {
			t.Fatal("review silently repaired unrelated tag projection", target)
		}
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id=?", item.ID, tag.ID) != 1 {
		t.Fatal("review changed the actual retained membership")
	}
}

func TestReviewDecisionReplaysAfterTagSourceRemoval(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Review replay tag")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review replay owner"})
	item, err = catalog.ReplaceTags(t.Context(), token, "review-replay-tag-setup", item.ID, item.Revision, []string{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	input := ReviewDecision{Action: "reject", ItemRevision: item.Revision}
	original, err := reviews.Decide(t.Context(), token, "review-tag-original-key", "review", 1, input)
	if err != nil {
		t.Fatal(err)
	}
	current := getCatalogItem(t, catalog, token, item.ID)
	if _, err = catalog.ReplaceTags(t.Context(), token, "review-remove-membership", item.ID, current.Revision, []string{}); err != nil {
		t.Fatal(err)
	}
	tag, err = taxonomy.GetTag(t.Context(), token, tag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = taxonomy.DeleteTag(t.Context(), token, "review-delete-tag", tag.ID, tag.Revision); err != nil {
		t.Fatal(err)
	}
	if replay, err := reviews.Decide(t.Context(), token, "review-tag-original-key", "review", 1, input); err != nil || !reflect.DeepEqual(replay, original) {
		t.Fatal("original-key reconciliation depended on removed current tags", replay, err)
	}
}

func TestReviewDecisionHandlesLargeLegacyTagMembership(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Large legacy tag owner"})
	for index := 0; index < 105; index++ {
		id := fmt.Sprintf("legacy-tag-%03d", index)
		execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", id, id)
		execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('tag',?,1)", id)
		execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", item.ID, id)
		execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('item_tag',?,1)", projectionPair(item.ID, id))
	}
	// The synthetic legacy membership was never materialized into this Item's
	// search projection; the explicit review may publish its verified source.
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "review-large-legacy-tags", "review", 1,
		ReviewDecision{Action: "reject", ItemRevision: item.Revision})
	if err != nil || result.State != "rejected" || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=?", item.ID) != 105 {
		t.Fatal("review truncated or rejected a valid large legacy membership", result, err)
	}
	if !strings.Contains(projectedSearchText(t, s, "item", item.ID), "legacy-tag-104") {
		t.Fatal("review search publication lost a legacy tag")
	}
}

func TestReviewDecisionPreservesBoundedLegacyTagIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		valid    bool
	}{
		{"control and maximum width", "\x00/家" + strings.Repeat("😀", 125), true},
		{"oversized", strings.Repeat("😀", 129), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Legacy identity owner"})
			execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", tc.id, "Legacy exact tag")
			execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('tag',?,1)", tc.id)
			execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", item.ID, tc.id)
			execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('item_tag',?,1)", projectionPair(item.ID, tc.id))
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			value, err := reviews.Decide(t.Context(), token, "review-legacy-tag-identity", "review", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision})
			if tc.valid {
				if err != nil || value.State != "rejected" || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id=?", item.ID, tc.id) != 1 {
					t.Fatal("valid retained tag identity was not preserved", value, err)
				}
			} else {
				if err == nil || value != (Review{}) {
					t.Fatal("oversized tag identity returned a successful review", value, err)
				}
				requireDomainState(t, s, before)
			}
		})
	}
}

func TestReviewDecisionRejectsInvalidExistingTagAuthority(t *testing.T) {
	for _, damage := range []struct {
		name string
		run  func(*testing.T, *Store, Item, Tag)
	}{
		{"missing tag counter", func(t *testing.T, s *Store, _ Item, tag Tag) {
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", tag.ID)
			execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='tag' AND entity_id=?", tag.ID)
		}},
		{"missing membership counter", func(t *testing.T, s *Store, item Item, tag Tag) {
			identity := projectionPair(item.ID, tag.ID)
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity)
			execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity)
		}},
		{"invalid tag projection", func(t *testing.T, s *Store, _ Item, tag Tag) {
			execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='tag' AND entity_id=?", tag.ID)
		}},
		{"invalid membership projection", func(t *testing.T, s *Store, item Item, tag Tag) {
			execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='item_tag' AND entity_id=?", projectionPair(item.ID, tag.ID))
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Review authority tag")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review authority owner"})
			item, err = catalog.ReplaceTags(t.Context(), token, "review-tag-authority-setup", item.ID, item.Revision, []string{tag.ID})
			if err != nil {
				t.Fatal(err)
			}
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			damage.run(t, s, item, tag)
			before := domainState(t, s)
			if value, err := reviews.Decide(t.Context(), token, "review-tag-invalid-authority", "review", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision}); !errors.Is(err, ErrDomainState) || value != (Review{}) {
				t.Fatal("invalid tag authority returned a successful review", damage.name, value, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewDecisionRejectsLateTagSourceAndProjectionChanges(t *testing.T) {
	for _, damage := range []struct {
		name string
		sql  func(Item, Tag, Tag) string
	}{
		{"equivalent tag text", func(_ Item, first, second Tag) string {
			parts := strings.SplitN(second.Name, "\n", 2)
			return fmt.Sprintf("UPDATE tags SET name='%s' WHERE id='%s'; UPDATE tags SET name='%s' WHERE id='%s'",
				first.Name+"\n"+parts[0], first.ID, parts[1], second.ID)
		}},
		{"tag projection", func(_ Item, first, _ Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json='{}' WHERE entity_type='tag' AND entity_id='%s'", first.ID)
		}},
		{"equivalent tag projection bytes", func(_ Item, first, _ Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='tag' AND entity_id='%s'", first.ID)
		}},
		{"deleted tag projection", func(_ Item, first, _ Tag) string {
			return fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='tag' AND entity_id='%s'", first.ID)
		}},
		{"tag revision", func(_ Item, first, _ Tag) string {
			return fmt.Sprintf(`UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='tag' AND entity_id='%s';
 UPDATE current_projections SET entity_revision=entity_revision+1 WHERE entity_type='tag' AND entity_id='%s'`, first.ID, first.ID)
		}},
		{"membership projection", func(item Item, first, _ Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json='{}' WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", item.ID, first.ID)
		}},
		{"equivalent membership projection bytes", func(item Item, first, _ Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", item.ID, first.ID)
		}},
		{"deleted membership projection", func(item Item, first, _ Tag) string {
			return fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", item.ID, first.ID)
		}},
		{"membership revision", func(item Item, first, _ Tag) string {
			return fmt.Sprintf(`UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s');
 UPDATE current_projections SET entity_revision=entity_revision+1 WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')`, item.ID, first.ID, item.ID, first.ID)
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			first := createTag(t, taxonomy, token, "Alpha\nOne")
			second := createTag(t, taxonomy, token, "Beta\nTwo")
			if first.ID > second.ID {
				first, second = second, first
			}
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Membership source owner"})
			item, err = catalog.ReplaceTags(t.Context(), token, "review-tag-source-membership", item.ID, item.Revision, []string{first.ID, second.ID})
			if err != nil {
				t.Fatal(err)
			}
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "ReviewedKeyword", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER damage_review_tag AFTER UPDATE OF last_seen_at ON sessions BEGIN "+damage.sql(item, first, second)+"; END")
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "review-tag-damage", "review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("review accepted late tag source or projection damage", damage.name, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}
