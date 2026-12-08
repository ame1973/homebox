package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"homebox/migrations"
)

func mediaDigestIndexPriorFixture(t *testing.T) (string, *Store) {
	t.Helper()
	path, old := classificationIndexRootThirtyOneFixture(t)
	all, err := migrations.Load()
	if err != nil || len(all) < 33 || all[31].Version != 32 || all[32].Version != 33 {
		t.Fatal("missing Media digest index migration", err)
	}
	previous := all[31]
	execSQL(t, old.db, previous.SQL)
	execSQL(t, old.db, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(?,?,'2026')`, previous.Version, previous.Filename)
	execSQL(t, old.db, `INSERT INTO schema_migration_checksums VALUES(?,?,?)`, previous.Version, previous.Filename, previous.Checksum)
	return path, old
}

func mediaDigestSourceSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	return scalar[string](t, db, `SELECT json_group_array(json_array(hex(CAST(id AS BLOB)),hex(CAST(storage_key AS BLOB)),
 hex(CAST(sha256 AS BLOB)),hex(CAST(perceptual_hash AS BLOB)),verification,width,height,bytes,created_at))
 FROM (SELECT * FROM media ORDER BY id COLLATE BINARY)`)
}

func requireMediaDigestPlan(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, tc := range []struct {
		name, statement string
		args            []any
	}{
		{"first", `SELECT CASE WHEN length(CAST(id AS BLOB))<=512 THEN id END FROM media
 WHERE sha256 COLLATE BINARY=? ORDER BY id COLLATE BINARY LIMIT ?`, []any{strings.Repeat("a", 64), 101}},
		{"continuation", `SELECT CASE WHEN length(CAST(id AS BLOB))<=512 THEN id END FROM media
 WHERE sha256 COLLATE BINARY=? AND id COLLATE BINARY>? ORDER BY id COLLATE BINARY LIMIT ?`, []any{strings.Repeat("a", 64), "position", 101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tc.statement, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			var details []string
			for rows.Next() {
				var node, parent, unused int
				var detail string
				if err = rows.Scan(&node, &parent, &unused, &detail); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				details = append(details, detail)
			}
			if err = errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(details, "\n")
			if !strings.Contains(plan, "idx_media_sha256_id") || strings.Contains(plan, "USE TEMP B-TREE") {
				t.Fatal("exact digest and ordered ID page did not use its supporting index", details)
			}
		})
	}
}

func TestMediaDigestIndexMigrationPreservesRetainedClaimsAndSnapshot(t *testing.T) {
	path, old := mediaDigestIndexPriorFixture(t)
	seedDigestClaims(t, old, []string{"retained/家\x00", "unlinked", "same-digest"}, strings.Repeat("a", 64))
	seedDigestClaims(t, old, []string{"other-digest"}, strings.Repeat("b", 64))
	before, source := domainState(t, old), mediaDigestSourceSnapshot(t, old.db)
	epoch := scalar[string](t, old.db, `SELECT dataset_epoch FROM sync_state`)
	if err := old.db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), Config{Path: path, Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Report().From != 32 || s.Report().To < 33 || s.Report().BackupPath == "" || scalar[string](t, s.db, `SELECT dataset_epoch FROM sync_state`) != epoch {
		t.Fatal("digest index migration changed scope or omitted its recovery snapshot")
	}
	requireDomainState(t, s, before)
	if mediaDigestSourceSnapshot(t, s.db) != source || scalar[int](t, s.db, `SELECT COUNT(*) FROM sqlite_schema WHERE name='idx_media_sha256_id'`) != 1 {
		t.Fatal("migration changed retained claims or omitted the index")
	}
	if err = VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("pre-migration snapshot did not verify", err)
	}
	backup, err := openSQL(s.Report().BackupPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if mediaDigestSourceSnapshot(t, backup) != source {
		backup.Close()
		t.Fatal("pre-migration snapshot changed retained claims")
	}
	if err = backup.Close(); err != nil {
		t.Fatal(err)
	}
	if err = VerifySnapshot(t.Context(), s.Report().BackupPath); err != nil {
		t.Fatal("snapshot changed after the read-only comparison", err)
	}
	requireMediaDigestPlan(t, s.db)
}

func TestMediaDigestIndexMigrationRollsBackLateLedgerFailure(t *testing.T) {
	path, old := mediaDigestIndexPriorFixture(t)
	seedDigestClaims(t, old, []string{"retained\x00", "unlinked"}, strings.Repeat("a", 64))
	execSQL(t, old.db, `CREATE TRIGGER fail_digest_index BEFORE INSERT ON schema_migration_checksums WHEN NEW.version=33 BEGIN
 SELECT RAISE(ABORT,'digest index ledger failure'); END`)
	before, source := domainState(t, old), mediaDigestSourceSnapshot(t, old.db)
	ddl, err := schemaDescription(t.Context(), old.db)
	if err != nil {
		t.Fatal(err)
	}
	if err = old.db.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(t.Context(), Config{Path: path, Migrate: true}); err == nil {
		_ = s.Close()
		t.Fatal("failed ledger write committed the digest index")
	} else if !strings.Contains(err.Error(), "verified recovery snapshot retained") {
		t.Fatal("failed migration did not retain a verified recovery snapshot", err)
	}
	unchanged := rawDatabase(t, path)
	defer unchanged.Close()
	requireDomainState(t, &Store{db: unchanged}, before)
	actual, err := schemaDescription(t.Context(), unchanged)
	if err != nil || !reflect.DeepEqual(actual, ddl) || scalar[int](t, unchanged, `SELECT MAX(version) FROM schema_migrations`) != 32 ||
		scalar[int](t, unchanged, `SELECT COUNT(*) FROM sqlite_schema WHERE name='idx_media_sha256_id'`) != 0 || mediaDigestSourceSnapshot(t, unchanged) != source {
		t.Fatal("failed migration leaked schema or changed retained data", err)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), "migration-backups", "*.sqlite"))
	if err != nil || len(backups) != 1 || VerifySnapshot(t.Context(), backups[0]) != nil {
		t.Fatal("failed migration did not preserve a verified snapshot", err)
	}
}

func TestMediaDigestIndexSupportsActualQueries(t *testing.T) {
	s := openTestStore(t)
	requireMediaDigestPlan(t, s.db)
}
