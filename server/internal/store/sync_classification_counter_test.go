package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSyncClassificationRevisionLookupsUseTargetedIndexes(t *testing.T) {
	s := openTestStore(t)
	for _, kind := range []string{"category", "tag", "item_tag"} {
		for _, query := range []struct {
			statement, index string
			args             []any
		}{
			{`SELECT MAX(entity_revision) FROM sync_changes WHERE entity_type='` + kind + `' AND entity_id=?`, "idx_sync_change_classification_revision", []any{"id"}},
			{`SELECT MAX(r.entity_revision) FROM sync_snapshot_rows r JOIN sync_snapshots s ON s.id=r.snapshot_id
 WHERE r.entity_type='` + kind + `' AND r.entity_id=? AND s.server_instance_id=? AND s.dataset_epoch=? AND s.projection_version=?`,
				"idx_sync_snapshot_classification_revision", []any{"id", "instance", "epoch", 1}},
		} {
			rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query.statement, query.args...)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for rows.Next() {
				var node, parent, unused int
				var detail string
				if err = rows.Scan(&node, &parent, &unused, &detail); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				found = found || strings.Contains(detail, query.index)
			}
			if err = errors.Join(rows.Err(), rows.Close()); err != nil || !found {
				t.Fatal("classification revision lookup did not use its target index", kind, query.index, err)
			}
		}
	}
}

func TestSyncClassificationCounterChecksRetainedScope(t *testing.T) {
	for _, kind := range []string{"category", "tag", "item_tag"} {
		t.Run(kind, func(t *testing.T) {
			s := openTestStore(t)
			id := "classification/家\x00"
			if kind == "item_tag" {
				id = projectionPair("item/家\x00", "tag/😀\x00")
			}
			execSQL(t, s.db, "INSERT INTO projection_revisions VALUES(?,?,5)", kind, id)
			execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,'delete',3,NULL,'2026-11-27T00:00:00Z'),('item',?,'delete',999,NULL,'2026-11-27T00:00:00Z')`, kind, id, id)
			for _, scope := range []struct {
				id, epoch string
				revision  int
			}{{"same", "", 5}, {"other", "other-epoch", 999}} {
				if scope.epoch == "" {
					execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT ?,server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`, scope.id)
				} else {
					execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT ?,server_instance_id,?,1,0,'2026','2026','ready' FROM sync_state`, scope.id, scope.epoch)
				}
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES(?,0,?,?,?,'{}')`, scope.id, kind, id, scope.revision)
			}
			tx, err := s.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			dataset, err := readSyncDataset(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			counter, err := readSyncClassificationCounter(t.Context(), tx, dataset, kind, id)
			if err != nil || !counter.Valid || counter.Int64 != 5 {
				t.Fatal("unrelated classification history changed the counter", counter, err)
			}
			execSyncCoverageSQL(t, tx, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,'delete',6,NULL,'2026-11-27T00:00:00Z')`, kind, id)
			if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); !errors.Is(err, ErrDomainState) {
				t.Fatal("counter behind retained change was accepted", err)
			}
			execSyncCoverageSQL(t, tx, "UPDATE projection_revisions SET revision=6 WHERE entity_type=? AND entity_id=?", kind, id)
			execSyncCoverageSQL(t, tx, "UPDATE sync_snapshot_rows SET entity_revision=7 WHERE snapshot_id='same'")
			if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); !errors.Is(err, ErrDomainState) {
				t.Fatal("counter behind same-dataset snapshot was accepted", err)
			}
			execSyncCoverageSQL(t, tx, "DELETE FROM sync_changes WHERE entity_type=? AND entity_id=?", kind, id)
			execSyncCoverageSQL(t, tx, "DELETE FROM sync_snapshot_rows WHERE entity_type=? AND entity_id=?", kind, id)
			execSyncCoverageSQL(t, tx, "DELETE FROM projection_revisions WHERE entity_type=? AND entity_id=?", kind, id)
			dataset.Floor = 1
			if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); !errors.Is(err, ErrDomainState) {
				t.Fatal("missing counter after retention was treated as new", err)
			}
			dataset.Floor = 0
			if value, err := readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); err != nil || value.Valid {
				t.Fatal("unpruned missing counter was fabricated", value, err)
			}
			execSyncCoverageSQL(t, tx, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,'delete',1,NULL,'2026-11-27T00:00:00Z')`, kind, id)
			if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); !errors.Is(err, ErrDomainState) {
				t.Fatal("missing counter with retained history was treated as new", err)
			}
			execSyncCoverageSQL(t, tx, "DELETE FROM sync_changes WHERE entity_type=? AND entity_id=?", kind, id)
			execSyncCoverageSQL(t, tx, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('same',0,?,?,1,'{}')`, kind, id)
			if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); !errors.Is(err, ErrDomainState) {
				t.Fatal("missing counter with a same-dataset snapshot was treated as new", err)
			}
			execSyncCoverageSQL(t, tx, "DELETE FROM sync_snapshot_rows WHERE entity_type=? AND entity_id=?", kind, id)
			execSyncCoverageSQL(t, tx, "INSERT INTO projection_revisions VALUES(?,?,?)", kind, id, maxSafeInteger)
			execSyncCoverageSQL(t, tx, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,'delete',9007199254740992,NULL,'2026-11-27T00:00:00Z')`, kind, id)
			if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, kind, id); !errors.Is(err, ErrDomainState) {
				t.Fatal("unsafe retained classification revision was accepted", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = readSyncClassificationCounter(ctx, tx, dataset, kind, id); !errors.Is(err, context.Canceled) {
				t.Fatal("canceled classification history returned a counter", err)
			}
		})
	}
}

func TestSyncClassificationCounterRejectsInvalidKindsAndIdentities(t *testing.T) {
	s := openTestStore(t)
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	dataset, err := readSyncDataset(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct{ kind, id string }{
		{"item", "id"}, {"category' OR 1=1--", "id"}, {"category", ""}, {"tag", strings.Repeat("x", 129)},
		{"item_tag", `["item", "tag"]`}, {"item_tag", fmt.Sprintf("[%q]", "item")},
	} {
		if _, err = readSyncClassificationCounter(t.Context(), tx, dataset, target.kind, target.id); !errors.Is(err, ErrDomainState) {
			t.Fatal("invalid classification identity returned a counter", target, err)
		}
	}
}
