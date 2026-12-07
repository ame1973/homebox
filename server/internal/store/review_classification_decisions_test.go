package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestReviewClassificationRejectPreservesCuratedSources(t *testing.T) {
	for _, field := range []string{"category", "tag"} {
		for _, state := range []string{"needs_review", "accepted", "corrected"} {
			t.Run(field+"/"+state, func(t *testing.T) {
				s, catalog, reviews, auth, _, token := reviewFixture(t)
				taxonomy, err := NewTaxonomy(auth)
				if err != nil {
					t.Fatal(err)
				}
				category := createCategory(t, taxonomy, token, "Curated category", nil)
				tag := createTag(t, taxonomy, token, "Curated tag")
				item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Curated owner", CategoryID: &category.ID})
				item, err = catalog.ReplaceTags(t.Context(), token, "classification-review-tags", item.ID, item.Revision, []string{tag.ID})
				if err != nil {
					t.Fatal(err)
				}
				inventory, err := NewInventory(auth)
				if err != nil {
					t.Fatal(err)
				}
				unit, err := inventory.CreateUnit(t.Context(), token, "classification-review-unit", item.ID, item.Revision, UnitCreate{})
				if err != nil {
					t.Fatal(err)
				}
				item = getCatalogItem(t, catalog, token, item.ID)
				const raw, correction = "PrivateClassificationCandidate", "PrivateClassificationCorrection"
				var corrected, reviewed, effective *string
				if state != "needs_review" {
					reviewed = testPointer("2026-11-27T00:00:00Z")
					effective = testPointer(raw)
				}
				if state == "corrected" {
					corrected, effective = testPointer(correction), testPointer(correction)
				}
				seedSyncReviewSource(t, s, item.ID, "review-classification", field, state, raw, corrected, reviewed, nil, effective)
				before := domainState(t, s)
				classificationChanges := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type IN ('category','tag','item_tag')")
				classificationCounters := scalar[string](t, s.db, `SELECT json_group_array(json_array(entity_type,entity_id,revision)) FROM
 (SELECT entity_type,entity_id,revision FROM projection_revisions WHERE entity_type IN ('category','tag','item_tag') ORDER BY entity_type,entity_id)`)
				classificationCurrent := scalar[string](t, s.db, `SELECT json_group_array(json_array(entity_type,entity_id,entity_revision,payload_json,updated_at)) FROM
 (SELECT entity_type,entity_id,entity_revision,payload_json,updated_at FROM current_projections WHERE entity_type IN ('category','tag','item_tag') ORDER BY entity_type,entity_id)`)
				input := ReviewDecision{Action: "reject", ItemRevision: item.Revision}
				rejected, err := reviews.Decide(t.Context(), token, "classification-review-reject", "review-classification", 1, input)
				if err != nil || rejected.Revision != 2 || rejected.State != "rejected" || rejected.EffectiveValue != nil ||
					rejected.RawValue != raw || !reflect.DeepEqual(rejected.CorrectedValue, corrected) || rejected.ReviewedAt == nil {
					t.Fatal("explicit classification rejection lost private review source", rejected, err)
				}
				after := domainState(t, s)
				for _, table := range []string{"categories", "tags", "item_tags"} {
					if before[table] != after[table] {
						t.Fatal("rejecting a suggestion changed curated classification", table)
					}
				}
				actual := getCatalogItem(t, catalog, token, item.ID)
				if actual.Revision != item.Revision+1 || !reflect.DeepEqual(actual.ItemData, item.ItemData) {
					t.Fatal("rejection changed curated Item fields", actual)
				}
				if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type IN ('category','tag','item_tag')") != classificationChanges ||
					scalar[string](t, s.db, `SELECT json_group_array(json_array(entity_type,entity_id,revision)) FROM
 (SELECT entity_type,entity_id,revision FROM projection_revisions WHERE entity_type IN ('category','tag','item_tag') ORDER BY entity_type,entity_id)`) != classificationCounters ||
					scalar[string](t, s.db, `SELECT json_group_array(json_array(entity_type,entity_id,entity_revision,payload_json,updated_at)) FROM
 (SELECT entity_type,entity_id,entity_revision,payload_json,updated_at FROM current_projections WHERE entity_type IN ('category','tag','item_tag') ORDER BY entity_type,entity_id)`) != classificationCurrent {
					t.Fatal("rejection changed unrelated classification projections or revisions")
				}
				for _, target := range []struct{ kind, id string }{{"item", item.ID}, {"unit", unit.ID}} {
					text := projectedSearchText(t, s, target.kind, target.id)
					if strings.Contains(text, raw) || strings.Contains(text, correction) ||
						!strings.Contains(text, category.Name) || !strings.Contains(text, tag.Name) {
						t.Fatal("rejection exposed candidate text or lost curated search", target.kind, text)
					}
				}
				for _, table := range []string{"search_fts", "unit_search_fts"} {
					for _, candidate := range []string{raw, correction} {
						if scalar[int](t, s.db, "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", candidate) != 0 {
							t.Fatal("rejected classification text entered FTS", table)
						}
					}
				}
				projection := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='ai_review' AND entity_id=?", rejected.ID)
				frozen := scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE entity_type='ai_review' AND entity_id=?", rejected.ID)
				if strings.Contains(projection, raw) || strings.Contains(projection, correction) || projection != frozen ||
					scalar[string](t, s.db, "SELECT json_type(payload_json,'$.effective_value') FROM current_projections WHERE entity_type='ai_review' AND entity_id=?", rejected.ID) != "null" ||
					scalar[int](t, s.db, "SELECT COUNT(*) FROM mutation_events WHERE operation='patch_ai_reviews_id'") != 1 {
					t.Fatal("rejection did not atomically publish a redacted review and audit")
				}
				if replay, err := reviews.Decide(t.Context(), token, "classification-review-reject", rejected.ID, 1, input); err != nil || !reflect.DeepEqual(replay, rejected) {
					t.Fatal("original-key reconciliation changed the rejection", replay, err)
				}
			})
		}
	}
}

func TestReviewClassificationRejectReconcilesAfterSourceRemoval(t *testing.T) {
	for _, field := range []string{"category", "tag"} {
		t.Run(field, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Removed review owner"})
			seedSyncReviewSource(t, s, item.ID, "removed-classification-review", field, "needs_review", "private", nil, nil, nil, nil)
			input := ReviewDecision{Action: "reject", ItemRevision: item.Revision}
			original, err := reviews.Decide(t.Context(), token, "classification-reconcile-original", "removed-classification-review", 1, input)
			if err != nil {
				t.Fatal(err)
			}
			item = getCatalogItem(t, catalog, token, item.ID)
			if _, err = catalog.Delete(t.Context(), token, "classification-remove-owner", item.ID, item.Revision); err != nil {
				t.Fatal(err)
			}
			if scalar[int](t, s.db, "SELECT COUNT(*) FROM ai_review_entries WHERE id='removed-classification-review'") != 0 {
				t.Fatal("fixture did not remove the original review source")
			}
			replay, err := reviews.Decide(t.Context(), token, "classification-reconcile-original", "removed-classification-review", 1, input)
			if err != nil || !reflect.DeepEqual(replay, original) {
				t.Fatal("original rejection did not reconcile after source removal", replay, err)
			}
		})
	}
}

func TestReviewClassificationRejectRollsBackLateMembershipChange(t *testing.T) {
	for _, field := range []string{"category", "tag"} {
		t.Run(field, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Retained tag")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Rollback classification owner"})
			item, err = catalog.ReplaceTags(t.Context(), token, "classification-rollback-setup", item.ID, item.Revision, []string{tag.ID})
			if err != nil {
				t.Fatal(err)
			}
			seedSyncReviewSource(t, s, item.ID, "classification-rollback", field, "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, `CREATE TRIGGER classification_remove_tag AFTER UPDATE OF last_seen_at ON sessions BEGIN
 DELETE FROM item_tags; END`)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "classification-late-rollback", "classification-rollback", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("classification rejection committed a changed membership", result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewClassificationRejectDoesNotExpandUnknownFields(t *testing.T) {
	for _, field := range []string{"categories", "tags", "category_id", "Category", "__proto__"} {
		t.Run(field, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Unknown classification field"})
			seedSyncReviewSource(t, s, item.ID, "unknown-classification", field, "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "classification-unknown-field", "unknown-classification", 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision})
			if !errors.Is(err, ErrDomainInput) || result != (Review{}) {
				t.Fatal("unknown classification field accepted a rejection", field, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewClassificationRejectRequiresOriginalProofAndExplicitIntent(t *testing.T) {
	for _, field := range []string{"category", "tag"} {
		t.Run(field, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Classification proof owner"})
			seedSyncReviewSource(t, s, item.ID, "classification-proof", field, "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			for _, test := range []struct {
				name     string
				revision int64
				input    ReviewDecision
				want     error
			}{
				{"accept", 1, ReviewDecision{Action: "accept", ItemRevision: item.Revision}, ErrDomainInput},
				{"correct", 1, ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: testPointer("other")}, ErrDomainInput},
				{"reject with correction", 1, ReviewDecision{Action: "reject", ItemRevision: item.Revision, CorrectedValue: testPointer("other")}, ErrDomainInput},
				{"stale review", 2, ReviewDecision{Action: "reject", ItemRevision: item.Revision}, ErrRevisionConflict},
				{"stale Item", 1, ReviewDecision{Action: "reject", ItemRevision: item.Revision + 1}, ErrRevisionConflict},
			} {
				result, err := reviews.Decide(t.Context(), token, "classification-invalid-"+strings.ReplaceAll(test.name, " ", "-"), "classification-proof", test.revision, test.input)
				if !errors.Is(err, test.want) || result != (Review{}) {
					t.Fatal("invalid classification intent or proof succeeded", test.name, result, err)
				}
				requireDomainState(t, s, before)
			}
		})
	}
}
