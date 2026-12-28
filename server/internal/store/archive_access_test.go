//go:build linux

package store

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func runAccessReset(t *testing.T, db *Store) error {
	t.Helper()
	ctx := t.Context()
	conn, err := db.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := checkRecoveryInventory(ctx, tx)
	if err = errors.Join(err, tx.Rollback()); err != nil {
		t.Fatal(err)
	}
	return resetDrillAccess(ctx, conn, inventory)
}

// Start with demonstrably valid capabilities, not an expired fixture cookie.
func exerciseRecoveredAccess(t *testing.T, db *Store) {
	t.Helper()
	ctx := t.Context()
	auth, err := db.NewAuth(AuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	_, old := login(t, auth)
	_, grant := issueGrant(t, auth, old, "drill-reauth")
	before, err := auth.ReadSyncStatus(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	delta := testSyncDeltaCursor(t, db, auth, before.HighWatermark)
	limits := syncPageLimits{Records: 1, PayloadBytes: 4096, PageBytes: 8192}
	if _, err = auth.readSyncDeltaPage(ctx, old, delta, limits); err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(auth)
	if err != nil {
		t.Fatal(err)
	}
	first, err := inventory.PageStock(ctx, old, "", 1, StockFilters{})
	if err != nil || first.NextCursor == nil {
		t.Fatal("missing pre-reset stock cursor", err)
	}
	if err = runAccessReset(t, db); err != nil {
		t.Fatal(err)
	}
	if _, err = auth.Authenticate(ctx, old); !errors.Is(err, ErrAuthentication) {
		t.Fatal("old login survived", err)
	}
	if err = consumeGrant(ctx, auth, old, grant); !errors.Is(err, ErrAuthentication) {
		t.Fatal("old grant survived", err)
	}
	_, fresh := login(t, auth)
	if err = consumeGrant(ctx, auth, fresh, grant); !errors.Is(err, ErrReauthRequired) {
		t.Fatal("reused old grant after login", err)
	}
	after, err := auth.ReadSyncStatus(ctx, fresh)
	if err != nil || after.DatasetEpoch == before.DatasetEpoch || after.ServerInstanceID != before.ServerInstanceID || after.HighWatermark != before.HighWatermark {
		t.Fatal("unexpected dataset after reset", err)
	}
	if _, err = inventory.PageStock(ctx, fresh, *first.NextCursor, 1, StockFilters{}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatal("old stock cursor survived", err)
	}
	if _, err = auth.readSyncDeltaPage(ctx, fresh, delta, limits); !errors.Is(err, ErrSyncResetRequired) {
		t.Fatal("old delta did not require reset", err)
	}
}

func TestArchiveAccessReset(t *testing.T) {
	fixture, _ := inventoryFixture(t)
	exerciseRecoveredAccess(t, fixture.store)
}

func TestArchiveAccessResetRejectsSkippedWritesAtomically(t *testing.T) {
	for _, event := range []string{"UPDATE ON sync_state", "UPDATE ON sessions", "DELETE ON auth_reauth_grants", "INSERT ON security_audit"} {
		t.Run(event, func(t *testing.T) {
			fixture, _ := inventoryFixture(t)
			db := fixture.store
			_, grant := issueGrant(t, fixture.auth, fixture.token, "drill-failure")
			epoch := scalar[string](t, db.db, "SELECT dataset_epoch FROM sync_state")
			execSQL(t, db.db, "CREATE TRIGGER ignore_reset BEFORE "+event+" BEGIN SELECT RAISE(IGNORE); END")
			if err := runAccessReset(t, db); err == nil {
				t.Fatal("ignored reset write accepted")
			}
			execSQL(t, db.db, "DROP TRIGGER ignore_reset")
			if scalar[string](t, db.db, "SELECT dataset_epoch FROM sync_state") != epoch || scalar[int](t, db.db, "SELECT COUNT(*) FROM security_audit WHERE event_type='recovery_access_drill'") != 0 {
				t.Fatal("partial reset persisted")
			}
			if err := consumeGrant(t.Context(), fixture.auth, fixture.token, grant); err != nil {
				t.Fatal("failed reset modified credentials", err)
			}
		})
	}
}

func TestArchiveAccessResetInvalidatesBootstrap(t *testing.T) {
	db, auth, _ := authFixture(t)
	token, _, err := auth.IssueBootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = runAccessReset(t, db); err != nil {
		t.Fatal(err)
	}
	if scalar[int](t, db.db, "SELECT COUNT(*) FROM auth_bootstrap") != 0 {
		t.Fatal("retained bootstrap capability")
	}
	if _, err = auth.Setup(t.Context(), token, "owner", testAdminPassword); err == nil {
		t.Fatal("accepted old bootstrap token")
	}
}

func TestArchiveAccessRehearsalWithholdsReportOnFailure(t *testing.T) {
	ctx := t.Context()
	fixture, _ := inventoryFixture(t)
	execSQL(t, fixture.store.db, `CREATE TRIGGER skip_audit BEFORE INSERT ON security_audit BEGIN SELECT RAISE(IGNORE); END`)
	path, _, err := fixture.store.snapshot(ctx, privateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	// Isolate post-decryption behavior with a synthetic plaintext stream.
	var stream bytes.Buffer
	if err = StreamRecoverySet(ctx, path, privateTempDir(t), "fixture", "build", &stream); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(privateTempDir(t), "test.tar")
	if err = os.WriteFile(input, stream.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(stream.Bytes())
	scratch := archiveScratch(t)
	for _, rehearse := range []bool{false, true} {
		report, err := VerifyRecoveryArchive(ctx, input, hex.EncodeToString(sum[:]), scratch, rehearse, func(in, out *os.File, size int64) error {
			_, err := io.CopyN(out, in, size)
			return err
		})
		requireEmptyScratch(t, scratch)
		if !rehearse && (err != nil || report.Inventory.Items != 2) {
			t.Fatal("default verification failed", err)
		}
		if rehearse && (!errors.Is(err, ErrDomainState) || report != (RecoveryArchiveReport{})) {
			t.Fatal("failed rehearsal did not withhold report", err)
		}
	}
}

func TestArchiveAccessRehearsalBounds(t *testing.T) {
	var stream bytes.Buffer
	if err := tar.NewWriter(&stream).WriteHeader(&tar.Header{Name: "db/homebox.sqlite", Typeflag: tar.TypeReg, Size: maxAccessDrillDatabase + 1}); err != nil {
		t.Fatal(err)
	}
	if err := resetArchiveCopy(t.Context(), tar.NewReader(&stream), RecoveryInventory{}, nil); !errors.Is(err, errInvalidArchive) {
		t.Fatal("expected refusal before reading a large member", err)
	}
}
