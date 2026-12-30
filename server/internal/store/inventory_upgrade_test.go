package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"homebox/internal/password"
	"homebox/migrations"
)

// Build the actual schema prefix, never a current database with a shortened ledger.
func TestInventoryUpgradeFromSerialIndexPredecessor(t *testing.T) {
	ctx := t.Context()
	all, err := migrations.Load()
	if err != nil || len(all) < 34 || all[33].Version != 34 {
		t.Fatal("missing serial index migration", err)
	}
	path := filepath.Join(privateTempDir(t), "inventory.sqlite")
	old := &Store{path: path, db: rawDatabase(t, path)}
	if _, err := old.migrate(ctx, Config{Migrate: true, ReserveBytes: defaultReserveBytes}, all[:33]); err != nil {
		t.Fatal(err)
	}
	services := func(s *Store, setup bool) (*Catalog, *Inventory, *Locations, string) {
		t.Helper()
		auth, err := s.NewAuth(AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
		if err != nil {
			t.Fatal(err)
		}
		if setup {
			provision(t, auth)
			_, initial := login(t, auth)
			if _, err := auth.ChangePassword(ctx, initial, "upgrade-password", testAdminPassword, changedAdminPassword); err != nil {
				t.Fatal(err)
			}
		}
		_, token, err := auth.Login(ctx, "家中管理員", changedAdminPassword)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := NewCatalog(auth)
		if err != nil {
			t.Fatal(err)
		}
		inventory, err := NewInventory(auth)
		if err != nil {
			t.Fatal(err)
		}
		locations, err := NewLocations(auth)
		if err != nil {
			t.Fatal(err)
		}
		return catalog, inventory, locations, token
	}
	catalog, inventory, locations, token := services(old, true)
	room := createLocation(t, locations, token, "ROOM", nil)
	box := createLocation(t, locations, token, "BOX", &room.ID)
	camera := createCatalogItem(t, catalog, token, ItemCreate{Name: "Camera"})
	const serial = "0007-Camera"
	unit, err := inventory.CreateUnit(ctx, token, "upgrade-unit", camera.ID, camera.Revision, UnitCreate{LocationID: &box.ID, SerialNumber: testPointer(serial)})
	if err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Flour", TrackingMode: testPointer("quantity"),
		UnitCode: testPointer("kg"), BaseUnit: testPointer("g"), ScaleFactor: testPointer(int64(1000))})
	input := StockReceive{ItemID: item.ID, TargetLocationID: box.ID, QuantityBase: 1500}
	receipt, err := inventory.Receive(ctx, token, "upgrade-receipt", item.Revision, input)
	if err != nil || receipt.ItemID != item.ID || receipt.LocationID != box.ID || receipt.QuantityBase != 1500 ||
		receipt.UnitCode != "kg" || receipt.BaseUnit != "g" || receipt.ScaleFactor != 1000 || receipt.Revision != 1 {
		t.Fatal("unexpected schema-33 receipt", err)
	}
	owner := getCatalogItem(t, catalog, token, item.ID)
	before := domainState(t, old)
	// The Compose drill requests a separate, consistent synthetic schema-33 copy.
	// Never publish over an existing directory or touch a supplied database.
	if dir := os.Getenv("HOMEBOX_TEST_SCHEMA33_DIR"); dir != "" {
		if !filepath.IsAbs(dir) || os.Mkdir(dir, 0o700) != nil {
			t.Fatal("expected a new private fixture directory")
		}
		if _, _, err := old.snapshot(ctx, dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if unexpected, err := Open(ctx, Config{Path: path}); !errors.Is(err, ErrMigrationRequired) {
		if unexpected != nil {
			unexpected.Close()
		}
		t.Fatal("opening schema 33 should require explicit migration", err)
	}
	upgraded, err := Open(ctx, Config{Path: path, Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	report := upgraded.Report()
	if report.From != 33 || report.To != len(all) || report.BackupPath == "" || report.LegacyAdopted {
		t.Fatal("expected a checksummed upgrade with a pre-migration snapshot")
	}
	requireDomainState(t, upgraded, before)

	check := func(s *Store, expectedUnit Unit, expectedStock Stock, pathIDs ...string) (*Inventory, string) {
		t.Helper()
		catalog, inventory, _, token := services(s, false)
		matches, err := catalog.SearchUnitIdentifiers(ctx, token, serial, "", 10)
		if err != nil || matches.NextCursor != nil || len(matches.Data) != 1 {
			t.Fatal("expected one exact serial match", err)
		}
		match := matches.Data[0]
		if !match.SerialNumberMatch || match.Item.ID != camera.ID || !reflect.DeepEqual(match.Unit, expectedUnit) || len(match.LocationPath) != len(pathIDs) {
			t.Fatal("serial lookup lost the Unit or its owner and placement")
		}
		for i, id := range pathIDs {
			if match.LocationPath[i].ID != id {
				t.Fatal("incorrect location ancestry")
			}
		}
		if replay, err := inventory.Receive(ctx, token, "upgrade-receipt", item.Revision, input); err != nil || replay != receipt {
			t.Fatal("pre-migration receipt did not replay exactly", err)
		}
		balances, err := inventory.PageStock(ctx, token, "", 10, StockFilters{ItemID: item.ID})
		if err != nil || balances.NextCursor != nil || len(balances.Data) != 1 || balances.Data[0] != expectedStock {
			t.Fatal("incorrect balance, measurement or Stock revision", err)
		}
		return inventory, token
	}
	inventory, token = check(upgraded, unit, receipt, room.ID, box.ID)
	moved, err := inventory.MoveUnit(ctx, token, "upgrade-move", unit.ID, unit.Revision, room.ID)
	unit.LocationID = &room.ID
	unit.Revision++
	if err != nil || !reflect.DeepEqual(moved, unit) {
		t.Fatal("could not move the original Unit after migration", err)
	}
	remaining, err := inventory.Consume(ctx, token, "upgrade-consume", owner.Revision, StockConsume{ItemID: item.ID, SourceLocationID: box.ID, QuantityBase: 125})
	want := receipt
	want.QuantityBase = 1375
	want.Revision++
	if err != nil || remaining != want {
		t.Fatal("could not consume from the original Stock after migration", err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	check(reopened, unit, want, room.ID)
	if health, err := reopened.Check(ctx); err != nil || !health.ForeignKeys || health.Integrity != "ok" || health.SchemaVersion != report.To {
		t.Fatal("reopened database failed integrity checks", err)
	}
	if err := VerifySnapshot(ctx, report.BackupPath); err != nil {
		t.Fatal(err)
	}
	backup, err := openSQL(report.BackupPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	requireDomainState(t, &Store{db: backup}, before)
}
