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

func TestSyncItemBackfillRevisionLookupsUseTargetedIndexes(t *testing.T) {
	s := openTestStore(t)
	for _, query := range []struct {
		name, statement, index string
		args                   []any
	}{
		{"change history", `SELECT MAX(entity_revision) FROM sync_changes WHERE entity_type='item' AND entity_id=?`, "idx_sync_change_item_revision", []any{"item-identity"}},
		{"snapshot history", `SELECT MAX(r.entity_revision) FROM sync_snapshot_rows r JOIN sync_snapshots s ON s.id=r.snapshot_id
 WHERE r.entity_type='item' AND r.entity_id=? AND s.server_instance_id=? AND s.dataset_epoch=? AND s.projection_version=?`,
			"idx_sync_snapshot_item_revision", []any{"item-identity", "instance", "epoch", 1}},
	} {
		t.Run(query.name, func(t *testing.T) {
			rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query.statement, query.args...)
			if err != nil {
				t.Fatal(err)
			}
			var plan []string
			for rows.Next() {
				var node, parent, unused int
				var detail string
				if err = rows.Scan(&node, &parent, &unused, &detail); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			if err = errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(plan, "\n"), query.index) {
				t.Fatal("Item revision lookup did not use its targeted index", query.index, plan)
			}
		})
	}
}

func TestSyncItemCounterSeparatesDatasetAndRejectsRegressedHistory(t *testing.T) {
	s := openTestStore(t)
	id := "retained-家\x00"
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item',?,5)", id)
	execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item',?,'upsert',3,'{}','2026-11-27T00:00:00Z'),('tag',?,'delete',999,NULL,'2026-11-27T00:00:00Z')`, id, id)
	execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'same-dataset',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
	execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('same-dataset',0,'item',?,5,'{}')`, id)
	execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'other-dataset',server_instance_id,'other-epoch',1,0,'2026','2026','ready' FROM sync_state`)
	execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('other-dataset',0,'item',?,999,'{}')`, id)
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	dataset, err := readSyncDataset(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	counter, err := readSyncItemCounter(t.Context(), tx, dataset, id)
	if err != nil || !counter.Valid || counter.Int64 != 5 {
		t.Fatal("unrelated kind or epoch changed the Item counter", counter, err)
	}
	execSyncCoverageSQL(t, tx, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item',?,'upsert',6,'{}','2026-11-27T00:00:00Z')`, id)
	if _, err = readSyncItemCounter(t.Context(), tx, dataset, id); !errors.Is(err, ErrDomainState) {
		t.Fatal("a counter behind retained Item changes was accepted", err)
	}
	execSyncCoverageSQL(t, tx, "UPDATE projection_revisions SET revision=6 WHERE entity_type='item' AND entity_id=?", id)
	if counter, err = readSyncItemCounter(t.Context(), tx, dataset, id); err != nil || !counter.Valid || counter.Int64 != 6 {
		t.Fatal("a valid Item counter advance was rejected", counter, err)
	}
	execSyncCoverageSQL(t, tx, "UPDATE sync_snapshot_rows SET entity_revision=7 WHERE snapshot_id='same-dataset' AND ordinal=0")
	if _, err = readSyncItemCounter(t.Context(), tx, dataset, id); !errors.Is(err, ErrDomainState) {
		t.Fatal("a counter behind a same-dataset snapshot was accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = readSyncItemCounter(ctx, tx, dataset, id); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled Item history returned a counter", err)
	}
	execSyncCoverageSQL(t, tx, "DELETE FROM sync_changes WHERE entity_type='item' AND entity_id=?", id)
	execSyncCoverageSQL(t, tx, "DELETE FROM sync_snapshot_rows WHERE entity_type='item' AND entity_id=?", id)
	execSyncCoverageSQL(t, tx, "DELETE FROM projection_revisions WHERE entity_type='item' AND entity_id=?", id)
	dataset.Floor = 1
	if _, err = readSyncItemCounter(t.Context(), tx, dataset, id); !errors.Is(err, ErrDomainState) {
		t.Fatal("a missing counter after pruning was treated as a new identity", err)
	}
	dataset.Floor = 0
	if counter, err = readSyncItemCounter(t.Context(), tx, dataset, id); err != nil || counter.Valid {
		t.Fatal("a genuinely absent unpruned identity was fabricated", counter, err)
	}
}

func itemIndexRootTwentyNineFixture(t *testing.T) (string, *Store) {
	t.Helper()
	path, old := snapshotProofRootTwentyEightFixture(t)
	all, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	migration := all[28]
	execSQL(t, old.db, migration.SQL)
	execSQL(t, old.db, "INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,'2026')", migration.Version, migration.Filename)
	execSQL(t, old.db, "INSERT INTO schema_migration_checksums VALUES(?,?,?)", migration.Version, migration.Filename, migration.Checksum)
	return path, old
}

func seedRetainedItemIndexHistory(t *testing.T, s *Store) (int64, string, []byte) {
	t.Helper()
	payload := ` { "id":"retained-item", "name":"original bytes" } `
	id := "retained-item"
	execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item',?,'upsert',7,?,'2026-11-27T00:00:00Z')`, id, payload)
	seq := scalar[int64](t, s.db, "SELECT MAX(seq) FROM sync_changes")
	execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'retained-item-snapshot',server_instance_id,dataset_epoch,1,0,'2026-11-27T00:00:00Z','2026-11-27T00:15:00Z','ready' FROM sync_state`)
	execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('retained-item-snapshot',0,'item',?,7,?)`, id, payload)
	proof := bytes.Repeat([]byte{0x5a}, 32)
	execSQL(t, s.db, "INSERT INTO sync_snapshot_row_proofs VALUES('retained-item-snapshot',0,?)", proof)
	execSQL(t, s.db, "INSERT INTO sync_snapshot_seals VALUES('retained-item-snapshot',1,?)", proof)
	execSQL(t, s.db, "INSERT INTO sync_snapshot_signer VALUES(1,?)", proof)
	return seq, payload, proof
}

func TestSyncItemRevisionIndexMigrationPreservesRetainedBytes(t *testing.T) {
	path, old := itemIndexRootTwentyNineFixture(t)
	seq, payload, proof := seedRetainedItemIndexHistory(t, old)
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
	if s.Report().From != 29 || s.Report().To < 30 || s.Report().BackupPath == "" || scalar[string](t, s.db, "SELECT dataset_epoch FROM sync_state") != epoch {
		t.Fatal("Item revision index migration changed scope or omitted its recovery snapshot")
	}
	requireDomainState(t, s, before)
	if !reflect.DeepEqual(projections, currentProjectionState(t, s)) ||
		scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != payload ||
		scalar[string](t, s.db, "SELECT payload_json FROM sync_snapshot_rows WHERE snapshot_id='retained-item-snapshot'") != payload ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT proof FROM sync_snapshot_row_proofs WHERE snapshot_id='retained-item-snapshot'"), proof) ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT proof FROM sync_snapshot_seals WHERE snapshot_id='retained-item-snapshot'"), proof) ||
		!bytes.Equal(scalar[[]byte](t, s.db, "SELECT key_proof FROM sync_snapshot_signer"), proof) {
		t.Fatal("Item revision index migration changed frozen source or proof bytes")
	}
	if err = VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("pre-migration snapshot did not verify", err)
	}
}

func TestSyncItemRevisionIndexMigrationRollsBackLateLedgerFailure(t *testing.T) {
	path, old := itemIndexRootTwentyNineFixture(t)
	seq, payload, proof := seedRetainedItemIndexHistory(t, old)
	execSQL(t, old.db, `CREATE TRIGGER fail_item_indexes BEFORE INSERT ON schema_migration_checksums WHEN NEW.version=30 BEGIN
 SELECT RAISE(ABORT,'Item index ledger failure'); END`)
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
		t.Fatal("failed ledger write committed the Item revision indexes")
	} else if !strings.Contains(err.Error(), "verified recovery snapshot retained") {
		t.Fatal("failed migration did not retain its recovery snapshot", err)
	}
	unchanged := rawDatabase(t, path)
	requireDomainState(t, &Store{db: unchanged}, before)
	actual, err := schemaDescription(t.Context(), unchanged)
	if err != nil || !reflect.DeepEqual(actual, ddl) || scalar[int](t, unchanged, "SELECT MAX(version) FROM schema_migrations") != 29 ||
		scalar[int](t, unchanged, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('idx_sync_change_item_revision','idx_sync_snapshot_item_revision')") != 0 ||
		scalar[string](t, unchanged, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != payload ||
		scalar[string](t, unchanged, "SELECT payload_json FROM sync_snapshot_rows WHERE snapshot_id='retained-item-snapshot'") != payload ||
		!bytes.Equal(scalar[[]byte](t, unchanged, "SELECT proof FROM sync_snapshot_row_proofs WHERE snapshot_id='retained-item-snapshot'"), proof) {
		t.Fatal("failed Item index migration leaked schema or changed retained data", err)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "migration-backups", "*.sqlite"))
	if err != nil || len(backups) != 1 || VerifySnapshot(t.Context(), backups[0]) != nil {
		t.Fatal("failed migration did not preserve a verified snapshot", err)
	}
}
