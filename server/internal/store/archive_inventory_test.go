package store

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// This drill uses only the CLI test's freshly created and verified synthetic
// archive. Never open a saved checkpoint or a real backup as a live Store.
func exerciseRecoveredInventory(t *testing.T, ctx context.Context, archive, expected string, secret []byte) (DatabaseSnapshot, string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "/usr/bin/gpg", "--no-options", "--batch", "--no-tty", "--no-symkey-cache",
		"--pinentry-mode", "loopback", "--passphrase-fd", "0", "--max-output", "16777216", "--output", "-", "--decrypt", archive)
	cmd.Stdin = bytes.NewReader(secret)
	plain, err := cmd.Output()
	if err != nil {
		t.Fatal("synthetic archive decryption failed", err)
	}
	reader := tar.NewReader(bytes.NewReader(plain))
	header, err := reader.Next()
	if err != nil || header.Name != "db/homebox.sqlite" || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > int64(len(plain)) {
		t.Fatal("missing recovered database", err)
	}
	data, err := io.ReadAll(reader)
	sum := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(sum[:]) != expected {
		t.Fatal("recovered database did not match the trusted checkpoint")
	}
	path := filepath.Join(archiveScratch(t), "drill.sqlite")
	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var objects string
	for _, reopened := range []bool{false, true} {
		db, err := Open(ctx, Config{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		if !reopened {
			exerciseRecoveredAccess(t, db)
		} else if scalar[int](t, db.db, "SELECT COUNT(*) FROM security_audit WHERE event_type='recovery_access_drill'") != 1 {
			t.Fatal("access drill audit did not survive restart")
		}
		storage := testMediaStorage(t, db)
		if !reopened {
			objects = filepath.Join(storage.path, "objects")
			recoverFixtureObjects(t, reader, storage)
		}
		checkRecoveredHoldings(t, ctx, db, storage, reopened)
		if err := errors.Join(storage.Close(), db.Close()); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := CreateDatabaseSnapshot(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, objects
}

func checkRecoveredHoldings(t *testing.T, ctx context.Context, db *Store, storage *mediaStorage, reopened bool) {
	t.Helper()
	auth, err := db.NewAuth(AuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	_, token := login(t, auth)
	inventory, err := NewInventory(auth)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	source, target, placement := int64(1500), int64(0), "source"
	if reopened {
		source, target, placement = 1000, 500, "target"
	}
	stock := allReadStock(t, inventory, token, StockFilters{}, 10)
	if len(stock) != 2 || stock[0].LocationID != "source" || stock[1].LocationID != "target" || stock[0].ItemID != stock[1].ItemID || stock[0].QuantityBase != source || stock[1].QuantityBase != target {
		t.Fatal("unexpected recovered balances")
	}
	item := getCatalogItem(t, catalog, token, stock[0].ItemID)
	unit, err := inventory.GetUnit(ctx, token, "unit")
	if err != nil || unit.LocationID == nil || *unit.LocationID != placement || unit.ItemID == item.ID {
		t.Fatal("unexpected recovered placement", err)
	}
	checkRecoveredMedia(t, ctx, storage, auth, token, item.ID)
	if reopened {
		return
	}
	move := StockTransfer{ItemID: item.ID, SourceLocationID: "source", TargetLocationID: "target", QuantityBase: 500}
	if _, err = inventory.Transfer(ctx, token, "drill-transfer", item.Revision, move); err != nil {
		t.Fatal(err)
	}
	if _, err = inventory.MoveUnit(ctx, token, "drill-move", unit.ID, unit.Revision, "target"); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveInventoryRejectsValidFilesWithInconsistentRecords(t *testing.T) {
	ctx := t.Context()
	fixture := holdingsFixture(t)
	assets := assetReader(t, fixture)
	profile, err := assets.PutProfile(ctx, fixture.token, "drill-profile", fixture.unit.ID, fixture.unit.Revision, manualProfileInput(fixture.individual.Revision, 100))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = assets.RecordUsage(ctx, fixture.token, "drill-usage", fixture.unit.ID, profile.Revision, usageInput(2)); err != nil {
		t.Fatal(err)
	}
	if _, err = assets.RecordCost(ctx, fixture.token, "drill-cost", fixture.unit.ID, profile.Revision+1, costInput(30)); err != nil {
		t.Fatal(err)
	}
	scratch := archiveScratch(t)
	dir, err := openPrivateMediaDirectory(scratch)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	objects := privateTempDir(t)
	check := func(db *Store) (RecoveryArchiveReport, error) {
		t.Helper()
		snapshot, _, err := db.snapshot(ctx, privateTempDir(t))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err = StreamRecoverySet(ctx, snapshot, objects, "fixture", "build", &buf); err != nil {
			t.Fatal("could not capture a checksummed archive", err)
		}
		got, err := verifyArchiveStream(ctx, scratch, dir, &buf, int64(buf.Len()))
		requireEmptyScratch(t, scratch)
		return got, err
	}
	got, err := check(fixture.store)
	if err != nil || got.Inventory.Assets != 1 || got.Inventory.CostEvents != 1 || got.Inventory.UsageEvents != 1 {
		t.Fatal("valid asset records did not verify", err)
	}
	base, _, err := fixture.store.snapshot(ctx, privateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, damage := range []struct {
		statement string
		want      error
	}{
		{"UPDATE stock_balances SET quantity_base=999 WHERE location_id='source'", ErrDomainState},
		{"UPDATE item_units SET location_id='target' WHERE id='unit'", ErrDomainState},
		{"DELETE FROM current_projections WHERE entity_type='cost'", errSyncAssetUncovered},
	} {
		db, err := Open(ctx, Config{Path: cloneFixtureSnapshot(t, base)})
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, db.db, damage.statement)
		got, err := check(db)
		if closeErr := db.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if !errors.Is(err, damage.want) || got != (RecoveryArchiveReport{}) {
			t.Fatal("inconsistent inventory passed or returned partial counts", err)
		}
	}
}
