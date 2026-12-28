package store

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManualSnapshotReopensIsolatedInventory(t *testing.T) {
	ctx := t.Context()
	f, inventory := inventoryFixture(t)
	path := f.store.path
	if _, err := CreateDatabaseSnapshot(ctx, path, 0); !errors.Is(err, ErrLocked) {
		t.Fatal("did not respect running owner", err)
	}
	if _, err := inventory.Transfer(ctx, f.token, "snapshot-transfer", f.quantity.Revision, StockTransfer{
		ItemID: f.quantity.ID, SourceLocationID: "source", TargetLocationID: "target", QuantityBase: 500,
	}); err != nil {
		t.Fatal(err)
	}
	execSQL(t, f.store.db, `INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at)
		VALUES('photo','private-photo',?,'image/jpeg',1,1,10,'2026')`, strings.Repeat("a", 64))
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	copy, err := CreateDatabaseSnapshot(ctx, path, 0)
	if err != nil || copy.MediaRows != 1 || copy.PendingMediaObjects != 0 || copy.SchemaVersion != f.store.Report().To {
		t.Fatal("snapshot report", copy, err)
	}
	if err = VerifySnapshot(ctx, copy.Path); err != nil {
		t.Fatal(err)
	}
	// Open a fresh copy, never the saved snapshot or the source. This test
	// exercises local data recovery, not a session-safe production cutover.
	db, err := Open(ctx, Config{Path: cloneFixtureSnapshot(t, copy.Path)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Check(ctx); err != nil {
		t.Fatal(err)
	}
	auth, err := db.NewAuth(AuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	auth.now = f.auth.now
	_, token := login(t, auth)
	reader, err := NewInventory(auth)
	if err != nil {
		t.Fatal(err)
	}
	rows := allReadStock(t, reader, token, StockFilters{}, 10)
	if len(rows) != 2 || rows[0].LocationID != "source" || rows[0].QuantityBase != 1000 || rows[1].LocationID != "target" || rows[1].QuantityBase != 500 {
		t.Fatal("restored stock did not match committed transfer")
	}
	unit, err := reader.GetUnit(ctx, token, f.unit.ID)
	if err != nil || unit.LocationID == nil || *unit.LocationID != "source" || unit.Revision != f.unit.Revision {
		t.Fatal("restored Unit placement or revision changed", err)
	}
	if err = VerifySnapshot(ctx, copy.Path); err != nil {
		t.Fatal("reopening the independent copy affected the snapshot", err)
	}
}

func TestManualSnapshotRefusesUnsafeSourcesAndDestinations(t *testing.T) {
	ctx := t.Context()
	path := cloneFixtureSnapshot(t, fixtureSchemaSnapshot(t))
	root := filepath.Join(filepath.Dir(path), "migration-backups")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := CreateDatabaseSnapshot(canceled, path, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := CreateDatabaseSnapshot(ctx, path, math.MaxUint64); !errors.Is(err, ErrInsufficientSpace) {
		t.Fatal("reserve overflow not rejected", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed preflight left an output tree", err)
	}
	other := privateTempDir(t)
	if err := os.Symlink(other, root); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateDatabaseSnapshot(ctx, path, 0); !errors.Is(err, ErrUnsafePath) {
		t.Fatal("followed destination link", err)
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Fatal("destination link target changed", err)
	}
	for _, suffix := range []string{"", ".lock", "-wal", "-shm", "-journal"} {
		file := cloneFixtureSnapshot(t, fixtureSchemaSnapshot(t))
		if suffix != "" {
			if err := os.WriteFile(file+suffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Link(file+suffix, file+".alias"); err != nil {
			t.Fatal(err)
		}
		if _, err := CreateDatabaseSnapshot(ctx, file, 0); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("accepted hard link for %q: %v", suffix, err)
		}
	}
}
