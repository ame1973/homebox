package store

import (
	"errors"
	"fmt"
	"testing"
)

func TestReviewCategoryRejectsRegressedHistoryForEqualAssignment(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	category := createCategory(t, taxonomy, token, "Current", nil)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Equal category history owner", CategoryID: &category.ID})
	path := reviewedCategoryPath(t, taxonomy, token, category.ID)
	seedSyncReviewSource(t, s, item.ID, "category-equal-history", "category", "needs_review", "private", nil, nil, nil, nil)
	execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('category',?,'delete',100,NULL,'2026-11-27T00:00:00Z')`, category.ID)
	before := domainState(t, s)
	result, err := reviews.Decide(t.Context(), token, "category-equal-history-check", "category-equal-history", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
	if !errors.Is(err, ErrDomainState) || result != (Review{}) {
		t.Fatal("equal Category decision accepted regressed target authority", result, err)
	}
	requireDomainState(t, s, before)
}

func TestReviewCategoryChecksBothOldAndSharedAncestorHistory(t *testing.T) {
	for _, affected := range []string{"old leaf", "shared ancestor"} {
		t.Run(affected, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Root", nil)
			old := createCategory(t, taxonomy, token, "Old", &root.ID)
			target := createCategory(t, taxonomy, token, "Target", &root.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Old category history owner", CategoryID: &old.ID})
			path := reviewedCategoryPath(t, taxonomy, token, target.ID, root.ID)
			seedSyncReviewSource(t, s, item.ID, "category-old-history", "category", "needs_review", "private", nil, nil, nil, nil)
			id := old.ID
			if affected == "shared ancestor" {
				id = root.ID
			}
			execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('category',?,'delete',100,NULL,'2026-11-27T00:00:00Z')`, id)
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "category-old-history-check", "category-old-history", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("category change accepted old/shared source behind retained history", affected, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewCategoryRejectsClassificationHistoryAheadOfCounter(t *testing.T) {
	for _, damage := range []string{"retained change", "same-dataset snapshot", "late retained change", "late snapshot"} {
		t.Run(damage, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			category := createCategory(t, taxonomy, token, "Target", nil)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Category history owner"})
			path := reviewedCategoryPath(t, taxonomy, token, category.ID)
			seedSyncReviewSource(t, s, item.ID, "category-history-review", "category", "needs_review", "private", nil, nil, nil, nil)
			switch damage {
			case "retained change":
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('category',?,'delete',7,NULL,'2026-11-27T00:00:00Z')`, category.ID)
			case "same-dataset snapshot":
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'classification-history',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('classification-history',0,'category',?,7,'{}')`, category.ID)
			case "late snapshot":
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'late-classification-history',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
				execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER category_late_snapshot AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('late-classification-history',0,'category','%s',7,'{}'); END`, category.ID))
			case "late retained change":
				execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER category_late_history AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('category','%s','delete',7,NULL,'2026-11-27T00:00:00Z'); END`, category.ID))
			}
			before := domainState(t, s)
			proofs := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs")
			snapshotRows := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_rows")
			result, err := reviews.Decide(t.Context(), token, "category-history-decision", "category-history-review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
			if !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("category review accepted a counter behind retained history", damage, result, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs") != proofs ||
				scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_rows") != snapshotRows {
				t.Fatal("failed category review retained a search proof or snapshot row")
			}
		})
	}
}
