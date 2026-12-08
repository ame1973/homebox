package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"homebox/migrations"
)

func unitIdentifierIndexPriorFixture(t *testing.T) (string, *Store) {
	t.Helper()
	path, old := mediaDigestIndexPriorFixture(t)
	all, err := migrations.Load()
	if err != nil || len(all) < 34 || all[32].Version != 33 || all[33].Version != 34 {
		t.Fatal("missing Unit identifier index migration", err)
	}
	previous := all[32]
	execSQL(t, old.db, previous.SQL)
	execSQL(t, old.db, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,'2026')`, previous.Version, previous.Filename)
	execSQL(t, old.db, `INSERT INTO schema_migration_checksums VALUES(?,?,?)`, previous.Version, previous.Filename, previous.Checksum)
	return path, old
}

func seedUnitIdentifierIndexRows(t *testing.T, s *Store) {
	t.Helper()
	seedUnmaterializedCatalogItem(t, s, "unit-index-owner", "Retained Unit owner")
	shared := "  Serial\x00é 001  "
	seedSearchUnit(t, s, "unit-index\x00a", "unit-index-owner", "INDEX-ASSET-A", &shared, "Exact notes")
	seedSearchUnit(t, s, "unit-index/b", "unit-index-owner", "INDEX-ASSET-B", &shared, "")
	seedSearchUnit(t, s, "unit-index-c", "unit-index-owner", "INDEX-ASSET-C", nil, "Unassigned serial")
	seedSearchUnit(t, s, "unit-index-d", "unit-index-owner", "INDEX-ASSET-D", testPointer(""), "Empty serial")
}

func requireUnitIdentifierPlans(t *testing.T, s *Store) {
	t.Helper()
	for _, position := range []string{"", "unit-index\x00a"} {
		name := "first"
		if position != "" {
			name = "continuation"
		}
		t.Run(name, func(t *testing.T) {
			query, args := unitIdentifierPageQuery("  Serial\x00é 001  ", position, 50)
			rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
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
			plan := strings.Join(details, "\n")
			if !strings.Contains(plan, "asset_code=?") || !strings.Contains(plan, "idx_units_serial_id") || strings.Contains(plan, "USE TEMP B-TREE") {
				t.Fatal("exact asset and serial branches lost ordered indexed lookups", plan)
			}
		})
	}
}

func TestUnitIdentifierIndexMigrationPreservesSourcesAndRecoverySnapshot(t *testing.T) {
	path, old := unitIdentifierIndexPriorFixture(t)
	seedUnitIdentifierIndexRows(t, old)
	before := domainState(t, old)
	epoch := scalar[string](t, old.db, `SELECT dataset_epoch FROM sync_state`)
	if err := old.db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), Config{Path: path, Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Report().From != 33 || s.Report().To < 34 || s.Report().BackupPath == "" || scalar[string](t, s.db, `SELECT dataset_epoch FROM sync_state`) != epoch {
		t.Fatal("Unit identifier index migration changed dataset identity or omitted recovery snapshot")
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, `SELECT COUNT(*) FROM sqlite_schema WHERE name='idx_units_serial_id'`) != 1 {
		t.Fatal("Unit serial lookup index was not installed")
	}
	if err := VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("pre-migration snapshot did not verify", err)
	}
	backup, err := openSQL(s.Report().BackupPath, true)
	if err != nil {
		t.Fatal(err)
	}
	requireDomainState(t, &Store{db: backup}, before)
	if scalar[int](t, backup, `SELECT MAX(version) FROM schema_migrations`) != 33 || scalar[int](t, backup, `SELECT COUNT(*) FROM sqlite_schema WHERE name='idx_units_serial_id'`) != 0 {
		t.Fatal("recovery snapshot did not preserve the previous schema")
	}
	if err = backup.Close(); err != nil {
		t.Fatal(err)
	}
	if err = VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("snapshot changed after its read-only comparison", err)
	}
	requireUnitIdentifierPlans(t, s)
}

func TestUnitIdentifierIndexMigrationRollsBackLateLedgerFailure(t *testing.T) {
	path, old := unitIdentifierIndexPriorFixture(t)
	seedUnitIdentifierIndexRows(t, old)
	execSQL(t, old.db, `CREATE TRIGGER fail_unit_identifier_index BEFORE INSERT ON schema_migration_checksums WHEN NEW.version=34 BEGIN
 SELECT RAISE(ABORT,'Unit identifier index ledger failure'); END`)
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
		t.Fatal("failed migration committed the Unit identifier index")
	} else if !strings.Contains(err.Error(), "verified recovery snapshot retained") {
		t.Fatal("failed migration did not retain a verified snapshot", err)
	}
	unchanged := rawDatabase(t, path)
	defer unchanged.Close()
	requireDomainState(t, &Store{db: unchanged}, before)
	actual, err := schemaDescription(t.Context(), unchanged)
	if err != nil || !reflect.DeepEqual(actual, ddl) || scalar[int](t, unchanged, `SELECT MAX(version) FROM schema_migrations`) != 33 ||
		scalar[int](t, unchanged, `SELECT COUNT(*) FROM sqlite_schema WHERE name='idx_units_serial_id'`) != 0 {
		t.Fatal("failed migration leaked schema or source changes", err)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "migration-backups", "*.sqlite"))
	if err != nil || len(backups) != 1 || VerifySnapshot(t.Context(), backups[0]) != nil {
		t.Fatal("failed migration did not preserve its verified snapshot", err)
	}
}

func TestUnitIdentifierIndexSupportsActualQueryPlans(t *testing.T) {
	s := openTestStore(t)
	requireUnitIdentifierPlans(t, s)
}
