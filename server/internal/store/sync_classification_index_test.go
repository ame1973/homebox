package store

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"homebox/migrations"
)

func classificationIndexRootThirtyOneFixture(t *testing.T) (string, *Store) {
	t.Helper()
	path, old := reviewIndexRootThirtyFixture(t)
	all, err := migrations.Load()
	if err != nil || len(all) < 32 || all[30].Version != 31 {
		t.Fatal("missing previous review-index migration", err)
	}
	migration := all[30]
	execSQL(t, old.db, migration.SQL)
	execSQL(t, old.db, "INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,'2026')", migration.Version, migration.Filename)
	execSQL(t, old.db, "INSERT INTO schema_migration_checksums VALUES(?,?,?)", migration.Version, migration.Filename, migration.Checksum)
	return path, old
}

func TestSyncClassificationIndexMigrationPreservesRetainedBytes(t *testing.T) {
	path, old := classificationIndexRootThirtyOneFixture(t)
	seq, payload, proof := seedRetainedItemIndexHistory(t, old)
	execSQL(t, old.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'classification-snapshot',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
	for ordinal, kind := range []string{"category", "tag", "item_tag"} {
		execSQL(t, old.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,'upsert',4,' {"retained":true} ','2026')`, kind, "retained-"+kind)
		execSQL(t, old.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('classification-snapshot',?,?,?,4,' {"retained":true} ')`, ordinal, kind, "retained-"+kind)
	}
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
	if s.Report().From != 31 || s.Report().To < 32 || s.Report().BackupPath == "" || scalar[string](t, s.db, "SELECT dataset_epoch FROM sync_state") != epoch {
		t.Fatal("classification index migration changed scope or omitted its recovery snapshot")
	}
	requireDomainState(t, s, before)
	if !reflect.DeepEqual(projections, currentProjectionState(t, s)) ||
		scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != payload ||
		scalar[int](t, s.db, `SELECT COUNT(*) FROM sync_snapshot_rows WHERE snapshot_id='classification-snapshot' AND payload_json=' {"retained":true} '`) != 3 ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT proof FROM sync_snapshot_row_proofs WHERE snapshot_id='retained-item-snapshot' AND ordinal=0"), proof) ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT proof FROM sync_snapshot_seals WHERE snapshot_id='retained-item-snapshot'"), proof) {
		t.Fatal("classification index migration changed retained data or proof bytes")
	}
	if err = VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("pre-migration snapshot did not verify", err)
	}
}

func TestSyncClassificationIndexMigrationRollsBackLateLedgerFailure(t *testing.T) {
	path, old := classificationIndexRootThirtyOneFixture(t)
	seq, payload, proof := seedRetainedItemIndexHistory(t, old)
	execSQL(t, old.db, `CREATE TRIGGER fail_classification_indexes BEFORE INSERT ON schema_migration_checksums WHEN NEW.version=32 BEGIN
 SELECT RAISE(ABORT,'classification index ledger failure'); END`)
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
		t.Fatal("failed ledger write committed classification indexes")
	} else if !strings.Contains(err.Error(), "verified recovery snapshot retained") {
		t.Fatal("failed migration did not retain its recovery snapshot", err)
	}
	unchanged := rawDatabase(t, path)
	requireDomainState(t, &Store{db: unchanged}, before)
	actual, err := schemaDescription(t.Context(), unchanged)
	if err != nil || !reflect.DeepEqual(actual, ddl) || scalar[int](t, unchanged, "SELECT MAX(version) FROM schema_migrations") != 31 ||
		scalar[int](t, unchanged, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('idx_sync_change_classification_revision','idx_sync_snapshot_classification_revision')") != 0 ||
		scalar[string](t, unchanged, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != payload ||
		!bytes.Equal(scalar[[]byte](t, unchanged, "SELECT proof FROM sync_snapshot_row_proofs WHERE snapshot_id='retained-item-snapshot' AND ordinal=0"), proof) {
		t.Fatal("failed classification index migration leaked schema or changed retained data", err)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "migration-backups", "*.sqlite"))
	if err != nil || len(backups) != 1 || VerifySnapshot(t.Context(), backups[0]) != nil {
		t.Fatal("failed classification index migration did not preserve a verified snapshot", err)
	}
}
