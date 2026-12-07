package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func legacyJobRows(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT id,kind,media_id,item_id,status,priority,attempts,lease_owner,
 lease_expires_at,available_at,model_id,model_revision,content_sha256,params_hash,error_message,created_at,updated_at
 FROM ai_jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var results [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err = rows.Scan(destinations...); err != nil {
			t.Fatal(err)
		}
		results = append(results, values)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// The immutable reference migration's partial unique index is not a complete
// job identity rule. Future producers must not treat it as one.
func TestLegacyAIJobDedupeIndexDoesNotProveCompleteJobIdentity(t *testing.T) {
	path, db := legacyFixture(t, 1)
	execSQL(t, db, `INSERT INTO items(id,name,tracking_mode,created_at,updated_at)
 VALUES('item-2','Other owner','quantity','2026','2026')`)
	digest, params := strings.Repeat("a", 64), strings.Repeat("b", 64)
	execSQL(t, db, `INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at)
 VALUES('image','private-image',?,'image/png',1,1,1,'2026')`, digest)
	insert := `INSERT INTO ai_jobs(id,kind,media_id,item_id,status,available_at,model_id,model_revision,content_sha256,params_hash,created_at,updated_at)
 VALUES(?,'classification',?,?,?,'2026','model','revision',?,?,'2026','2026')`
	execSQL(t, db, insert, "original", "image", "item-1", "pending", digest, params)
	if _, err := db.ExecContext(t.Context(), insert, "other-owner", "image", "item-2", "pending", digest, params); err == nil {
		t.Fatal("legacy index unexpectedly distinguished Item owners")
	}
	if count := scalar[int](t, db, "SELECT COUNT(*) FROM ai_jobs WHERE id='other-owner'"); count != 0 {
		t.Fatal("rejected source was partially inserted")
	}
	// Only the parameters change: this proves the other owner is valid and the
	// previous error arose from the legacy unique tuple, not its Item reference.
	execSQL(t, db, insert, "other-owner", "image", "item-2", "pending", digest, strings.Repeat("c", 64))
	execSQL(t, db, insert, "missing-params-a", "image", "item-1", "pending", digest, nil)
	execSQL(t, db, insert, "missing-params-b", "image", "item-1", "pending", digest, nil)
	if count := scalar[int](t, db, "SELECT COUNT(*) FROM ai_jobs WHERE item_id='item-1' AND params_hash IS NULL"); count != 2 {
		t.Fatal("legacy nullable keys did not preserve both records")
	}
	// Item-only jobs are outside the index's media_id predicate.
	execSQL(t, db, insert, "item-only-a", nil, "item-1", "pending", digest, params)
	execSQL(t, db, insert, "item-only-b", nil, "item-1", "pending", digest, params)
	if count := scalar[int](t, db, "SELECT COUNT(*) FROM ai_jobs WHERE media_id IS NULL"); count != 2 {
		t.Fatal("legacy index unexpectedly covered item-only jobs")
	}
	// Terminal jobs are excluded from this index by design.
	execSQL(t, db, insert, "completed", "image", "item-1", "completed", digest, params)

	// Upgrade the actual legacy schema only after closing its descriptor. Existing
	// ambiguous and terminal jobs must not be rewritten or silently deduplicated.
	before := legacyJobRows(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(t.Context(), Config{Path: path, Migrate: true, AllowLegacy: true})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if after := legacyJobRows(t, upgraded.db); after != before {
		t.Fatal("legacy upgrade changed retained job rows")
	}
	if err = VerifySnapshot(t.Context(), upgraded.Report().BackupPath); err != nil {
		t.Fatal("legacy job upgrade did not preserve a verified pre-migration snapshot", err)
	}
	backup, err := openSQL(upgraded.Report().BackupPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if saved := legacyJobRows(t, backup); saved != before {
		t.Fatal("pre-migration snapshot changed retained job rows")
	}
}
