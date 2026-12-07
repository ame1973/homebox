package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func reviewedTagProof(t *testing.T, taxonomy *Taxonomy, token, id string) ReviewTagProof {
	t.Helper()
	tag, err := taxonomy.GetTag(t.Context(), token, id)
	if err != nil {
		t.Fatal(err)
	}
	return ReviewTagProof{ID: tag.ID, Name: tag.Name, Revision: tag.Revision}
}

func TestReviewTagAppliesExplicitReviewedTarget(t *testing.T) {
	for _, action := range []string{"accept", "correct"} {
		t.Run(action, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			existing := createTag(t, taxonomy, token, "ExistingTag")
			target := createTag(t, taxonomy, token, "SelectedTag")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Tag review owner"})
			item, err = catalog.ReplaceTags(t.Context(), token, "tag-review-existing", item.ID, item.Revision, []string{existing.ID})
			if err != nil {
				t.Fatal(err)
			}
			inventory, err := NewInventory(auth)
			if err != nil {
				t.Fatal(err)
			}
			unit, err := inventory.CreateUnit(t.Context(), token, "tag-review-unit", item.ID, item.Revision, UnitCreate{})
			if err != nil {
				t.Fatal(err)
			}
			item = getCatalogItem(t, catalog, token, item.ID)
			proof := reviewedTagProof(t, taxonomy, token, target.ID)
			existingBefore := reviewedTagProof(t, taxonomy, token, existing.ID)
			seedSyncReviewSource(t, s, item.ID, "tag-review", "tag", "needs_review", "PrivateTagSuggestion", nil, nil, nil, nil)
			input := ReviewDecision{Action: action, ItemRevision: item.Revision, TagTarget: &proof}
			if action == "correct" {
				input.CorrectedValue = testPointer(target.Name)
			}
			result, err := reviews.Decide(t.Context(), token, "tag-apply-reviewed", "tag-review", 1, input)
			if err != nil || result.Revision != 2 || result.State != map[string]string{"accept": "accepted", "correct": "corrected"}[action] || result.EffectiveValue == nil {
				t.Fatal("explicit Tag decision failed", result, err)
			}
			wantEffective := "PrivateTagSuggestion"
			if action == "correct" {
				wantEffective = target.Name
			}
			if *result.EffectiveValue != wantEffective {
				t.Fatal("review lost its explicitly selected effective value", result)
			}
			after := getCatalogItem(t, catalog, token, item.ID)
			if after.Revision != item.Revision+1 || !reflect.DeepEqual(after.ItemData, item.ItemData) ||
				scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id IN (?,?)", item.ID, existing.ID, target.ID) != 2 {
				t.Fatal("tag decision changed Item fields or removed an existing Tag", after)
			}
			if got := reviewedTagProof(t, taxonomy, token, target.ID); got.Revision != proof.Revision+1 || got.Name != proof.Name {
				t.Fatal("selected Tag aggregate did not advance once", got)
			}
			if got := reviewedTagProof(t, taxonomy, token, existing.ID); got != existingBefore {
				t.Fatal("unrelated Tag aggregate changed", got)
			}
			identity := projectionPair(item.ID, target.ID)
			if scalar[int64](t, s.db, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity) != 1 ||
				scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='item_tag' AND entity_id=? AND operation='upsert'", identity) != 1 {
				t.Fatal("independent Tag membership projection was not published")
			}
			for _, scope := range []struct{ kind, id string }{{"item", item.ID}, {"unit", unit.ID}} {
				text := projectedSearchText(t, s, scope.kind, scope.id)
				if !strings.Contains(text, existing.Name) || !strings.Contains(text, target.Name) || strings.Contains(text, "PrivateTagSuggestion") {
					t.Fatal("search did not derive from the actual Tag membership", scope.kind, text)
				}
			}
			var audit struct {
				Tag                ReviewTagProof `json:"tag"`
				PreviouslyAssigned bool           `json:"previously_assigned"`
			}
			note := scalar[string](t, s.db, "SELECT note FROM mutation_events WHERE operation='patch_ai_reviews_id'")
			if json.Unmarshal([]byte(note), &audit) != nil || audit.Tag != proof || audit.PreviouslyAssigned {
				t.Fatal("audit did not retain the explicitly selected Tag", note)
			}
			updated, err := catalog.ReplaceTags(t.Context(), token, "tag-apply-manual-removal", item.ID, after.Revision, []string{existing.ID})
			if err != nil {
				t.Fatal(err)
			}
			latest := reviewedTagProof(t, taxonomy, token, target.ID)
			if _, err = taxonomy.DeleteTag(t.Context(), token, "tag-remove-original-target", target.ID, latest.Revision); err != nil {
				t.Fatal(err)
			}
			replay, err := reviews.Decide(t.Context(), token, "tag-apply-reviewed", "tag-review", 1, input)
			if err != nil || !reflect.DeepEqual(replay, result) {
				t.Fatal("original-key reconciliation did not preserve the Tag decision", replay, err)
			}
			current := getCatalogItem(t, catalog, token, item.ID)
			if !reflect.DeepEqual(current, updated) || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id=?", item.ID, target.ID) != 0 {
				t.Fatal("reconciliation reapplied a removed Tag", current)
			}
		})
	}
}

func TestReviewTagKeepsExistingMembershipWithoutRepair(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Existing")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Equal Tag owner"})
	item, err = catalog.ReplaceTags(t.Context(), token, "tag-equal-setup", item.ID, item.Revision, []string{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	proof := reviewedTagProof(t, taxonomy, token, tag.ID)
	identity := projectionPair(item.ID, tag.ID)
	linkRevision := scalar[int64](t, s.db, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity)
	seedSyncReviewSource(t, s, item.ID, "tag-equal-review", "tag", "needs_review", "private", nil, nil, nil, nil)
	changes := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type IN ('tag','item_tag')")
	result, err := reviews.Decide(t.Context(), token, "tag-review-equal", "tag-equal-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
	if err != nil || result.State != "accepted" {
		t.Fatal("explicit existing-Tag decision failed", result, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type IN ('tag','item_tag')") != changes ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity) != 0 ||
		scalar[int64](t, s.db, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity) != linkRevision ||
		reviewedTagProof(t, taxonomy, token, tag.ID) != proof {
		t.Fatal("equal membership changed or silently repaired Tag authority")
	}
	var audit struct {
		Tag                ReviewTagProof `json:"tag"`
		PreviouslyAssigned bool           `json:"previously_assigned"`
	}
	note := scalar[string](t, s.db, "SELECT note FROM mutation_events WHERE operation='patch_ai_reviews_id'")
	if json.Unmarshal([]byte(note), &audit) != nil || audit.Tag != proof || !audit.PreviouslyAssigned {
		t.Fatal("equal Tag audit did not preserve its existing membership", note)
	}
}

func TestReviewTagReusesRetainedMembershipCounter(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Recreated")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Recreated Tag owner"})
	item, err = catalog.ReplaceTags(t.Context(), token, "tag-recreate-add", item.ID, item.Revision, []string{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	item, err = catalog.ReplaceTags(t.Context(), token, "tag-recreate-remove", item.ID, item.Revision, []string{})
	if err != nil {
		t.Fatal(err)
	}
	identity := projectionPair(item.ID, tag.ID)
	before := scalar[int64](t, s.db, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity)
	if before != 2 {
		t.Fatal("fixture did not retain the independent tombstone counter", before)
	}
	proof := reviewedTagProof(t, taxonomy, token, tag.ID)
	// A retained independent counter remains authoritative after an earlier change is pruned.
	execSQL(t, s.db, "DELETE FROM sync_changes WHERE seq<=1")
	execSQL(t, s.db, "UPDATE sync_state SET min_retained_seq=1 WHERE singleton=1")
	seedSyncReviewSource(t, s, item.ID, "tag-recreate-review", "tag", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "tag-review-recreate", "tag-recreate-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
	if err != nil || result.State != "accepted" || scalar[int64](t, s.db, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity) != before+1 {
		t.Fatal("recreated membership did not advance its retained counter", result, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='item_tag' AND entity_id=? AND entity_revision=3 AND operation='upsert'", identity) != 1 {
		t.Fatal("recreated membership did not publish exactly one next revision")
	}
}

func TestReviewTagRejectsRegressedHistoryForExistingMembership(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Existing")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Existing Tag history owner"})
	item, err = catalog.ReplaceTags(t.Context(), token, "tag-existing-history-setup", item.ID, item.Revision, []string{tag.ID})
	if err != nil {
		t.Fatal(err)
	}
	proof := reviewedTagProof(t, taxonomy, token, tag.ID)
	seedSyncReviewSource(t, s, item.ID, "tag-existing-history", "tag", "needs_review", "private", nil, nil, nil, nil)
	execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item_tag',?,'delete',100,NULL,'2026-11-27T00:00:00Z')`, projectionPair(item.ID, tag.ID))
	before := domainState(t, s)
	result, err := reviews.Decide(t.Context(), token, "tag-existing-history-check", "tag-existing-history", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
	if !errors.Is(err, ErrDomainState) || result != (Review{}) {
		t.Fatal("equal Tag decision accepted regressed membership authority", result, err)
	}
	requireDomainState(t, s, before)
}

func TestReviewTagRejectsRegressedTargetAndPairHistory(t *testing.T) {
	for _, damage := range []string{"tag retained change", "tag snapshot", "pair missing counter history", "pair snapshot", "late tag history", "late pair history", "orphan current", "retention floor"} {
		t.Run(damage, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Target")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Tag history owner"})
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			identity := projectionPair(item.ID, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "tag-history-review", "tag", "needs_review", "private", nil, nil, nil, nil)
			switch damage {
			case "tag retained change":
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('tag',?,'delete',7,NULL,'2026-11-27T00:00:00Z')`, tag.ID)
			case "tag snapshot", "pair snapshot":
				kind, selected := "tag", tag.ID
				if damage == "pair snapshot" {
					kind, selected = "item_tag", identity
				}
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'tag-review-history',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('tag-review-history',0,?,?,7,'{}')`, kind, selected)
			case "pair missing counter history":
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item_tag',?,'delete',7,NULL,'2026-11-27T00:00:00Z')`, identity)
			case "late tag history":
				execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER late_tag_history AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('tag','%s','delete',7,NULL,'2026-11-27T00:00:00Z'); END`, tag.ID))
			case "late pair history":
				execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER late_tag_history AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item_tag',json_array('%s','%s'),'delete',7,NULL,'2026-11-27T00:00:00Z'); END`, item.ID, tag.ID))
			case "orphan current":
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", identity)
				execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('item_tag',?,1,json_object('item_id',?,'tag_id',?),'2026')`, identity, item.ID, tag.ID)
			case "retention floor":
				execSQL(t, s.db, "DELETE FROM sync_changes WHERE seq<=1")
				execSQL(t, s.db, "UPDATE sync_state SET min_retained_seq=1 WHERE singleton=1")
			}
			before := domainState(t, s)
			proofCount := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs")
			result, err := reviews.Decide(t.Context(), token, "tag-history-decision", "tag-history-review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("Tag review accepted inconsistent retained authority", damage, result, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs") != proofCount {
				t.Fatal("failed Tag review retained a search proof")
			}
		})
	}
}

func TestReviewTagRejectsLateOtherOwnerMembershipDamage(t *testing.T) {
	for _, damage := range []struct {
		name      string
		statement func(Item, Item, Tag) string
	}{
		{"removed member", func(other, _ Item, tag Tag) string {
			return fmt.Sprintf("DELETE FROM item_tags WHERE item_id='%s' AND tag_id='%s'", other.ID, tag.ID)
		}},
		{"added member", func(_, extra Item, tag Tag) string {
			return fmt.Sprintf("INSERT INTO item_tags(item_id,tag_id) VALUES('%s','%s')", extra.ID, tag.ID)
		}},
		{"changed owner source", func(other, _ Item, _ Tag) string {
			return fmt.Sprintf("UPDATE items SET name='Late owner' WHERE id='%s'", other.ID)
		}},
		{"equivalent owner current bytes", func(other, _ Item, _ Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='item' AND entity_id='%s'", other.ID)
		}},
		{"equivalent member current bytes", func(other, _ Item, tag Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", other.ID, tag.ID)
		}},
		{"deleted member current", func(other, _ Item, tag Tag) string {
			return fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", other.ID, tag.ID)
		}},
		{"advanced member counter", func(other, _ Item, tag Tag) string {
			return fmt.Sprintf(`UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s');
 UPDATE current_projections SET entity_revision=entity_revision+1 WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')`, other.ID, tag.ID, other.ID, tag.ID)
		}},
		{"late owner history", func(other, _ Item, _ Tag) string {
			return fmt.Sprintf(`INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item','%s','delete',100,NULL,'2026-11-27T00:00:00Z')`, other.ID)
		}},
		{"late member history", func(other, _ Item, tag Tag) string {
			return fmt.Sprintf(`INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item_tag',json_array('%s','%s'),'delete',100,NULL,'2026-11-27T00:00:00Z')`, other.ID, tag.ID)
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Shared target")
			other := createCatalogItem(t, catalog, token, ItemCreate{Name: "Other Tag owner"})
			other, err = catalog.ReplaceTags(t.Context(), token, "tag-other-owner-setup", other.ID, other.Revision, []string{tag.ID})
			if err != nil {
				t.Fatal(err)
			}
			extra := createCatalogItem(t, catalog, token, ItemCreate{Name: "Extra Tag owner"})
			execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair(extra.ID, tag.ID))
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Reviewed Tag owner"})
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "tag-other-owner-review", "tag", "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER damage_other_tag_owner AFTER UPDATE OF last_seen_at ON sessions BEGIN "+damage.statement(other, extra, tag)+"; END")
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-other-owner-damage", "tag-other-owner-review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("Tag decision accepted changed authority for another owner", damage.name, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewTagRollsBackLateMembershipAndProjectionDamage(t *testing.T) {
	for _, damage := range []struct {
		name, timing string
		statement    func(Item, Tag) string
	}{
		{"removed membership", "AFTER UPDATE OF last_seen_at ON sessions", func(item Item, tag Tag) string {
			return fmt.Sprintf("DELETE FROM item_tags WHERE item_id='%s' AND tag_id='%s'", item.ID, tag.ID)
		}},
		{"changed tag source", "AFTER UPDATE OF last_seen_at ON sessions", func(_ Item, tag Tag) string {
			return fmt.Sprintf("UPDATE tags SET name='LateName' WHERE id='%s'", tag.ID)
		}},
		{"changed tag current bytes", "AFTER UPDATE OF last_seen_at ON sessions", func(_ Item, tag Tag) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='tag' AND entity_id='%s'", tag.ID)
		}},
		{"deleted link current", "AFTER UPDATE OF last_seen_at ON sessions", func(item Item, tag Tag) string {
			return fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", item.ID, tag.ID)
		}},
		{"deleted tag frozen", "AFTER UPDATE OF last_seen_at ON sessions", func(_ Item, tag Tag) string {
			return fmt.Sprintf("DELETE FROM sync_changes WHERE entity_type='tag' AND entity_id='%s' AND entity_revision=(SELECT revision FROM projection_revisions WHERE entity_type='tag' AND entity_id='%s')", tag.ID, tag.ID)
		}},
		{"deleted link frozen", "AFTER UPDATE OF last_seen_at ON sessions", func(item Item, tag Tag) string {
			return fmt.Sprintf("DELETE FROM sync_changes WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", item.ID, tag.ID)
		}},
		{"duplicate link frozen", "AFTER UPDATE OF last_seen_at ON sessions", func(item Item, tag Tag) string {
			return fmt.Sprintf(`INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 SELECT entity_type,entity_id,operation,entity_revision,projection_json,created_at FROM sync_changes
 WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')`, item.ID, tag.ID)
		}},
		{"ignored membership insert", "BEFORE INSERT ON item_tags", func(_ Item, _ Tag) string {
			return "SELECT RAISE(IGNORE)"
		}},
		{"ignored tag projection", "BEFORE INSERT ON current_projections WHEN NEW.entity_type='tag'", func(_ Item, _ Tag) string {
			return "SELECT RAISE(IGNORE)"
		}},
		{"ignored membership projection", "BEFORE INSERT ON current_projections WHEN NEW.entity_type='item_tag'", func(_ Item, _ Tag) string {
			return "SELECT RAISE(IGNORE)"
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Target")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Tag rollback owner"})
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "tag-damage-review", "tag", "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER tag_review_damage "+damage.timing+" BEGIN "+damage.statement(item, tag)+"; END")
			before := domainState(t, s)
			proofs := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs")
			result, err := reviews.Decide(t.Context(), token, "tag-review-damage", "tag-damage-review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("Tag decision committed late damage", damage.name, result, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs") != proofs {
				t.Fatal("failed Tag review retained a search proof")
			}
		})
	}
}

func TestReviewTagRejectsDamagedOtherOwnerAuthority(t *testing.T) {
	for _, damage := range []string{"missing item counter", "invalid item current", "missing link counter", "invalid link current", "owner history", "link history", "owner snapshot", "link snapshot"} {
		t.Run(damage, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Shared")
			other := createCatalogItem(t, catalog, token, ItemCreate{Name: "Other owner"})
			other, err = catalog.ReplaceTags(t.Context(), token, "tag-other-damage-setup", other.ID, other.Revision, []string{tag.ID})
			if err != nil {
				t.Fatal(err)
			}
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Reviewed owner"})
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "tag-other-damaged", "tag", "needs_review", "private", nil, nil, nil, nil)
			identity := projectionPair(other.ID, tag.ID)
			switch damage {
			case "missing item counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", other.ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item' AND entity_id=?", other.ID)
			case "invalid item current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='item' AND entity_id=?", other.ID)
			case "missing link counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity)
			case "invalid link current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='item_tag' AND entity_id=?", identity)
			case "owner history", "link history":
				kind, selected := "item", other.ID
				if damage == "link history" {
					kind, selected = "item_tag", identity
				}
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,'delete',100,NULL,'2026-11-27T00:00:00Z')`, kind, selected)
			case "owner snapshot", "link snapshot":
				kind, selected := "item", other.ID
				if damage == "link snapshot" {
					kind, selected = "item_tag", identity
				}
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'tag-other-history',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('tag-other-history',0,?,?,100,'{}')`, kind, selected)
			}
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-other-damaged-check", "tag-other-damaged", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("Tag decision accepted damaged shared-owner authority", damage, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewTagPreservesLargeSharedLegacyOwnerSet(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Shared")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Reviewed shared Tag owner"})
	for index := 0; index < 105; index++ {
		id := fmt.Sprintf("legacy-shared-owner-%03d", index)
		if index == 104 {
			id = "\x00/家" + strings.Repeat("😀", 125)
		}
		execSQL(t, s.db, `INSERT INTO items(id,name,tracking_mode,created_at,updated_at)
 VALUES(?,?,'individual','2026','2026')`, id, fmt.Sprintf("Owner-%03d", index))
		execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item',?,1)", id)
		execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", id, tag.ID)
		execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair(id, tag.ID))
	}
	proof := reviewedTagProof(t, taxonomy, token, tag.ID)
	seedSyncReviewSource(t, s, item.ID, "shared-legacy-tag", "tag", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "tag-shared-legacy-owners", "shared-legacy-tag", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
	if err != nil || result.State != "accepted" || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE tag_id=?", tag.ID) != 106 {
		t.Fatal("Tag decision truncated or rejected shared legacy owners", result, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='item_tag'") != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='item'") != 1 {
		t.Fatal("Tag decision silently repaired unrelated legacy owner projections")
	}
}

func TestReviewTagPreservesExactBinaryMembershipOrder(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Mixed Tag identity owner"})
	for index, id := range []string{"\x00-existing", "", "𐀀"} {
		execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", id, fmt.Sprintf("Existing-%d", index))
		execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('tag',?,1)", id)
		execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", item.ID, id)
		execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair(item.ID, id))
	}
	target := ReviewTagProof{ID: "\x01/😀", Name: "Selected", Revision: 1}
	payload, err := json.Marshal(TagData{ID: target.ID, Name: target.Name})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", target.ID, target.Name)
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('tag',?,1)", target.ID)
	execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('tag',?,1,?,'2026')`, target.ID, string(payload))
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
	seedSyncReviewSource(t, s, item.ID, "binary-tag-review", "tag", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "tag-binary-order", "binary-tag-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &target})
	if err != nil || result.State != "accepted" || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=?", item.ID) != 4 {
		t.Fatal("Tag decision changed exact UTF-8 membership identity or order", result, err)
	}
}

func TestReviewTagPreservesExactLegacyTargetText(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Exact Tag owner"})
	id := "\x00/家" + strings.Repeat("😀", 125)
	name := "Selected\x00家 &"
	payload, err := json.Marshal(TagData{ID: id, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", id, name)
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('tag',?,1)", id)
	execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('tag',?,1,?,'2026')`, id, string(payload))
	seedSyncReviewSource(t, s, item.ID, "exact-tag-review", "tag", "needs_review", "private", nil, nil, nil, nil)
	proof := ReviewTagProof{ID: id, Name: name, Revision: 1}
	result, err := reviews.Decide(t.Context(), token, "tag-exact-legacy-target", "exact-tag-review", 1,
		ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &name, TagTarget: &proof})
	if err != nil || result.State != "corrected" || result.EffectiveValue == nil || *result.EffectiveValue != name {
		t.Fatal("valid legacy Tag text was changed", result, err)
	}
	identity := projectionPair(item.ID, id)
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id=?", item.ID, id) != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity) != 1 ||
		!strings.Contains(projectedSearchText(t, s, "item", item.ID), name) {
		t.Fatal("exact Tag identity, canonical link or name was lost")
	}
	var audit struct {
		Tag                ReviewTagProof `json:"tag"`
		PreviouslyAssigned bool           `json:"previously_assigned"`
	}
	note := scalar[string](t, s.db, "SELECT note FROM mutation_events WHERE operation='patch_ai_reviews_id'")
	if json.Unmarshal([]byte(note), &audit) != nil || audit.Tag != proof || audit.PreviouslyAssigned {
		t.Fatal("audit did not preserve the exact legacy Tag")
	}
}

func TestReviewTagSnapshotsTargetBeforeFingerprint(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Original Tag")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Tag snapshot owner"})
	seedSyncReviewSource(t, s, item.ID, "tag-snapshot", "tag", "needs_review", "private", nil, nil, nil, nil)
	proof := reviewedTagProof(t, taxonomy, token, tag.ID)
	original := proof
	input := ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof}
	clock := auth.now
	auth.now = func() time.Time {
		proof.ID = "other"
		proof.Name = "Changed"
		proof.Revision++
		return clock()
	}
	value, err := reviews.Decide(t.Context(), token, "tag-original-proof", "tag-snapshot", 1, input)
	auth.now = clock
	if err != nil || value.State != "accepted" || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id=?", item.ID, tag.ID) != 1 {
		t.Fatal("caller-owned Tag proof changed the decision", value, err)
	}
	input.TagTarget = &original
	if replay, err := reviews.Decide(t.Context(), token, "tag-original-proof", "tag-snapshot", 1, input); err != nil || !reflect.DeepEqual(replay, value) {
		t.Fatal("original Tag proof could not be reconciled", replay, err)
	}
}

func TestReviewTagSerializesCompetingTargets(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	first := createTag(t, taxonomy, token, "First")
	second := createTag(t, taxonomy, token, "Second")
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Concurrent Tag owner"})
	seedSyncReviewSource(t, s, item.ID, "tag-concurrent", "tag", "needs_review", "private", nil, nil, nil, nil)
	proofs := []ReviewTagProof{reviewedTagProof(t, taxonomy, token, first.ID), reviewedTagProof(t, taxonomy, token, second.ID)}
	type outcome struct {
		value Review
		err   error
	}
	results := make(chan outcome, len(proofs))
	start := make(chan struct{})
	var workers sync.WaitGroup
	for index, proof := range proofs {
		workers.Add(1)
		go func(index int, proof ReviewTagProof) {
			defer workers.Done()
			<-start
			value, err := reviews.Decide(t.Context(), token, fmt.Sprintf("tag-concurrent-%d", index), "tag-concurrent", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			results <- outcome{value, err}
		}(index, proof)
	}
	close(start)
	workers.Wait()
	close(results)
	accepted, conflicts := 0, 0
	for result := range results {
		switch {
		case result.err == nil && result.value.Revision == 2:
			accepted++
		case errors.Is(result.err, ErrRevisionConflict) && result.value == (Review{}):
			conflicts++
		default:
			t.Fatal("competing Tag reviews returned an unexpected result", result)
		}
	}
	if accepted != 1 || conflicts != 1 || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=?", item.ID) != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM mutation_events WHERE operation='patch_ai_reviews_id'") != 1 {
		t.Fatal("competing Tag decisions did not commit exactly once")
	}
}

func TestReviewTagPreservesLegacyMembershipAndNewWriteLimit(t *testing.T) {
	for _, test := range []struct {
		name     string
		count    int
		assigned bool
		allowed  bool
	}{
		{"add hundredth", 99, false, true},
		{"reject hundred-and-first", 100, false, false},
		{"review retained legacy member", 105, true, true},
		{"do not enlarge legacy set", 105, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			target := createTag(t, taxonomy, token, "Selected")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Legacy Tag owner"})
			proof := reviewedTagProof(t, taxonomy, token, target.ID)
			if test.assigned {
				execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", item.ID, target.ID)
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair(item.ID, target.ID))
			}
			count := test.count
			if test.assigned {
				count--
			}
			for index := 0; index < count; index++ {
				id := fmt.Sprintf("legacy-review-tag-%03d", index)
				execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", id, id)
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('tag',?,1)", id)
				execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", item.ID, id)
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair(item.ID, id))
			}
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
			seedSyncReviewSource(t, s, item.ID, "tag-legacy-review", "tag", "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-legacy-decision", "tag-legacy-review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !test.allowed {
				if !errors.Is(err, ErrDomainInput) || result != (Review{}) {
					t.Fatal("oversized new Tag set was accepted", result, err)
				}
				requireDomainState(t, s, before)
				return
			}
			want := test.count
			if !test.assigned {
				want++
			}
			if err != nil || result.State != "accepted" || scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=?", item.ID) != want ||
				scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE item_id=? AND tag_id=?", item.ID, target.ID) != 1 {
				t.Fatal("Tag decision truncated or rejected a valid retained set", result, err)
			}
		})
	}
}

func TestReviewTagRejectsRevisionOverflowWithoutEffects(t *testing.T) {
	for _, scope := range []string{"tag", "membership"} {
		t.Run(scope, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Target")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Overflow owner"})
			if scope == "tag" {
				tx, err := s.db.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				execSyncCoverageSQL(t, tx, "UPDATE projection_revisions SET revision=? WHERE entity_type='tag' AND entity_id=?", maxSafeInteger, tag.ID)
				execSyncCoverageSQL(t, tx, "UPDATE current_projections SET entity_revision=? WHERE entity_type='tag' AND entity_id=?", maxSafeInteger, tag.ID)
				if err = tx.Commit(); err != nil {
					t.Fatal(err)
				}
			} else {
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,?)", projectionPair(item.ID, tag.ID), maxSafeInteger)
			}
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "tag-overflow-review", "tag", "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-overflow-decision", "tag-overflow-review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !errors.Is(err, ErrRevisionOverflow) || result != (Review{}) {
				t.Fatal("overflowing Tag decision returned success", scope, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewTagRejectsDamagedTargetAuthority(t *testing.T) {
	for _, damage := range []string{"missing current", "invalid current", "missing counter", "missing source", "invalid current version"} {
		t.Run(damage, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Target")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Damaged Tag owner"})
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "damaged-tag-target", "tag", "needs_review", "private", nil, nil, nil, nil)
			switch damage {
			case "missing current":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", tag.ID)
			case "invalid current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='tag' AND entity_id=?", tag.ID)
			case "missing counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", tag.ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='tag' AND entity_id=?", tag.ID)
			case "missing source":
				execSQL(t, s.db, "DELETE FROM tags WHERE id=?", tag.ID)
			case "invalid current version":
				execSQL(t, s.db, "PRAGMA ignore_check_constraints=ON")
				execSQL(t, s.db, "UPDATE current_projections SET projection_version=2 WHERE entity_type='tag' AND entity_id=?", tag.ID)
				execSQL(t, s.db, "PRAGMA ignore_check_constraints=OFF")
			}
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-damaged-target", "damaged-tag-target", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if err == nil || result != (Review{}) {
				t.Fatal("damaged Tag target returned a decision", damage, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewTagRejectsTargetForOtherFields(t *testing.T) {
	for _, field := range []string{"keyword", "category", "title"} {
		t.Run(field, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Target")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Unexpected Tag proof owner"})
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			seedSyncReviewSource(t, s, item.ID, "unexpected-tag-proof", field, "needs_review", "private", nil, nil, nil, nil)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-unexpected-proof", "unexpected-tag-proof", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof})
			if !errors.Is(err, ErrDomainInput) || result != (Review{}) {
				t.Fatal("Tag proof was accepted for a different field", field, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewTagRequiresExactSelectedProof(t *testing.T) {
	for _, failure := range []string{"missing", "invalid id", "empty name", "zero revision", "stale revision", "stale name", "missing source", "correction mismatch", "unexpected category path", "target on reject"} {
		t.Run(failure, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			tag := createTag(t, taxonomy, token, "Target")
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Tag proof owner"})
			seedSyncReviewSource(t, s, item.ID, "tag-proof", "tag", "needs_review", "private", nil, nil, nil, nil)
			proof := reviewedTagProof(t, taxonomy, token, tag.ID)
			input := ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof}
			want := error(ErrDomainInput)
			switch failure {
			case "missing":
				input.TagTarget = nil
			case "invalid id":
				proof.ID = ""
			case "empty name":
				proof.Name = ""
			case "zero revision":
				proof.Revision = 0
			case "stale revision":
				proof.Revision++
				want = ErrRevisionConflict
			case "stale name":
				proof.Name = "Changed"
				want = ErrRevisionConflict
			case "missing source":
				proof.ID = "nonexistent"
				want = ErrNotFound
			case "correction mismatch":
				input.Action, input.CorrectedValue = "correct", testPointer("other")
			case "unexpected category path":
				input.CategoryPath = []ReviewCategoryProof{{ID: "category", Name: "Category", Revision: 1}}
			case "target on reject":
				input.Action = "reject"
			}
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "tag-invalid-proof", "tag-proof", 1, input)
			if !errors.Is(err, want) || result != (Review{}) {
				t.Fatal("invalid Tag target proof returned success", failure, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}
