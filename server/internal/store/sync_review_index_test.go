package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"homebox/migrations"
)

func TestSyncReviewRevisionLookupsUseTargetedIndexes(t *testing.T) {
	s := openTestStore(t)
	for _, query := range []struct {
		statement, index string
		args             []any
	}{
		{`SELECT MAX(entity_revision) FROM sync_changes WHERE entity_type='ai_review' AND entity_id=?`, "idx_sync_change_review_revision", []any{"review-id"}},
		{`SELECT MAX(r.entity_revision) FROM sync_snapshot_rows r JOIN sync_snapshots s ON s.id=r.snapshot_id
 WHERE r.entity_type='ai_review' AND r.entity_id=? AND s.server_instance_id=? AND s.dataset_epoch=? AND s.projection_version=?`,
			"idx_sync_snapshot_review_revision", []any{"review-id", "instance", "epoch", 1}},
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
			t.Fatal("review revision lookup did not use its partial index", query.index, err)
		}
	}
}

func TestSyncReviewCounterSeparatesDatasetsAndRejectsRegressedHistory(t *testing.T) {
	s := openTestStore(t)
	id := "review/家庭\x00"
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('ai_review',?,5)", id)
	execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('ai_review',?,'delete',3,NULL,'2026-11-27T00:00:00Z'),('item',?,'delete',999,NULL,'2026-11-27T00:00:00Z')`, id, id)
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
 VALUES(?,0,'ai_review',?,?,'{}')`, scope.id, id, scope.revision)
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
	if value, err := readSyncReviewCounter(t.Context(), tx, dataset, id); err != nil || !value.Valid || value.Int64 != 5 {
		t.Fatal("unrelated dataset or kind changed the review counter", value, err)
	}
	execSyncCoverageSQL(t, tx, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('ai_review',?,'delete',6,NULL,'2026-11-27T00:00:00Z')`, id)
	if _, err = readSyncReviewCounter(t.Context(), tx, dataset, id); !errors.Is(err, ErrDomainState) {
		t.Fatal("review counter behind retained changes was accepted", err)
	}
	execSyncCoverageSQL(t, tx, "UPDATE projection_revisions SET revision=6 WHERE entity_type='ai_review' AND entity_id=?", id)
	execSyncCoverageSQL(t, tx, "UPDATE sync_snapshot_rows SET entity_revision=7 WHERE snapshot_id='same'")
	if _, err = readSyncReviewCounter(t.Context(), tx, dataset, id); !errors.Is(err, ErrDomainState) {
		t.Fatal("review counter behind same-dataset snapshot was accepted", err)
	}
	execSyncCoverageSQL(t, tx, "DELETE FROM sync_changes WHERE entity_type='ai_review' AND entity_id=?", id)
	execSyncCoverageSQL(t, tx, "DELETE FROM sync_snapshot_rows WHERE entity_type='ai_review' AND entity_id=?", id)
	execSyncCoverageSQL(t, tx, "DELETE FROM projection_revisions WHERE entity_type='ai_review' AND entity_id=?", id)
	dataset.Floor = 1
	if _, err = readSyncReviewCounter(t.Context(), tx, dataset, id); !errors.Is(err, ErrDomainState) {
		t.Fatal("a missing counter after retention was treated as a new identity", err)
	}
	dataset.Floor = 0
	if value, err := readSyncReviewCounter(t.Context(), tx, dataset, id); err != nil || value.Valid {
		t.Fatal("absent unpruned counter was fabricated", value, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = readSyncReviewCounter(ctx, tx, dataset, id); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled review history returned a counter", err)
	}
}

func reviewIndexRootThirtyFixture(t *testing.T) (string, *Store) {
	t.Helper()
	path, old := itemIndexRootTwentyNineFixture(t)
	all, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	migration := all[29]
	execSQL(t, old.db, migration.SQL)
	execSQL(t, old.db, "INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,'2026')", migration.Version, migration.Filename)
	execSQL(t, old.db, "INSERT INTO schema_migration_checksums VALUES(?,?,?)", migration.Version, migration.Filename, migration.Checksum)
	return path, old
}

func TestSyncReviewRevisionIndexMigrationPreservesRetainedBytes(t *testing.T) {
	path, old := reviewIndexRootThirtyFixture(t)
	seq, payload, proof := seedRetainedItemIndexHistory(t, old)
	execSQL(t, old.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('ai_review','legacy-review','upsert',4,' {"state":"rejected"} ','2026')`)
	execSQL(t, old.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'review-snapshot',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
	execSQL(t, old.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('review-snapshot',0,'ai_review','legacy-review',4,' {"state":"rejected"} ')`)
	before, projections := domainState(t, old), currentProjectionState(t, old)
	epoch := scalar[string](t, old.db, "SELECT dataset_epoch FROM sync_state")
	if err := old.db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), Config{Path: path, Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Report().From != 30 || s.Report().To < 31 || s.Report().BackupPath == "" || scalar[string](t, s.db, "SELECT dataset_epoch FROM sync_state") != epoch {
		t.Fatal("review index migration changed scope or omitted its recovery snapshot")
	}
	requireDomainState(t, s, before)
	if !reflect.DeepEqual(projections, currentProjectionState(t, s)) ||
		scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != payload ||
		scalar[string](t, s.db, "SELECT payload_json FROM sync_snapshot_rows WHERE snapshot_id='review-snapshot' AND ordinal=0") != ` {"state":"rejected"} ` ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT proof FROM sync_snapshot_row_proofs WHERE snapshot_id='retained-item-snapshot' AND ordinal=0"), proof) ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT proof FROM sync_snapshot_seals WHERE snapshot_id='retained-item-snapshot'"), proof) {
		t.Fatal("review index migration changed retained source or proof bytes")
	}
	if err = VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("pre-migration snapshot did not verify", err)
	}
}

func TestSyncReviewRevisionIndexMigrationRollsBackLateLedgerFailure(t *testing.T) {
	path, old := reviewIndexRootThirtyFixture(t)
	seq, payload, proof := seedRetainedItemIndexHistory(t, old)
	execSQL(t, old.db, `CREATE TRIGGER fail_review_indexes BEFORE INSERT ON schema_migration_checksums WHEN NEW.version=31 BEGIN
 SELECT RAISE(ABORT,'review index ledger failure'); END`)
	before := domainState(t, old)
	ddl, err := schemaDescription(t.Context(), old.db)
	if err != nil {
		t.Fatal(err)
	}
	if err = old.db.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(t.Context(), Config{Path: path, Migrate: true}); err == nil {
		_ = s.Close()
		t.Fatal("failed ledger write committed review indexes")
	} else if !strings.Contains(err.Error(), "verified recovery snapshot retained") {
		t.Fatal("failed migration did not retain its recovery snapshot", err)
	}
	unchanged := rawDatabase(t, path)
	requireDomainState(t, &Store{db: unchanged}, before)
	actual, err := schemaDescription(t.Context(), unchanged)
	if err != nil || !reflect.DeepEqual(actual, ddl) || scalar[int](t, unchanged, "SELECT MAX(version) FROM schema_migrations") != 30 ||
		scalar[int](t, unchanged, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('idx_sync_change_review_revision','idx_sync_snapshot_review_revision')") != 0 ||
		scalar[string](t, unchanged, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != payload ||
		!bytes.Equal(scalar[[]byte](t, unchanged, "SELECT proof FROM sync_snapshot_row_proofs WHERE snapshot_id='retained-item-snapshot'"), proof) {
		t.Fatal("failed review index migration leaked schema or changed retained data", err)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "migration-backups", "*.sqlite"))
	if err != nil || len(backups) != 1 || VerifySnapshot(t.Context(), backups[0]) != nil {
		t.Fatal("failed review index migration did not preserve a verified snapshot", err)
	}
}
