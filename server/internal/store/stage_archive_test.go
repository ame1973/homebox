//go:build linux

package store

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func checkStagedAccess(t *testing.T, path string) {
	t.Helper()
	for _, file := range []string{path, path + ".sha256"} {
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o400 {
			t.Fatal("unsafe stage file", err)
		}
	}
	db, err := openSQL(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if scalar[int](t, db, `SELECT COUNT(*) FROM security_audit WHERE event_type='recovery_access_drill'`) != 1 ||
		scalar[int](t, db, `SELECT COUNT(*) FROM sessions`) == 0 ||
		scalar[int](t, db, `SELECT COUNT(*) FROM sessions WHERE revoked_at IS NULL OR dataset_epoch=(SELECT dataset_epoch FROM sync_state)`) != 0 ||
		scalar[int](t, db, `SELECT COUNT(*) FROM auth_reauth_grants`) != 0 || scalar[int](t, db, `SELECT COUNT(*) FROM auth_bootstrap`) != 0 {
		t.Fatal("access reset did not persist")
	}
}

func TestStageArchivePreservesCompetingTargetAndWithholdsPartialCopies(t *testing.T) {
	ctx := t.Context()
	snapshot, objects, _ := snapshotMediaFixture(t)
	var plain bytes.Buffer
	if err := StreamRecoverySet(ctx, snapshot.Path, objects, "test", "test", &plain); err != nil {
		t.Fatal(err)
	}
	expected := RecoveryArchiveReport{SnapshotMediaReport: SnapshotMediaReport{Originals: 2, Thumbnails: 2, Links: 3},
		Inventory: RecoveryInventory{Locations: 3, Items: 2, Units: 1, NonzeroStock: 1, ZeroStock: 1}}
	for _, scenario := range []string{"competing", "cancel", "truncated", "counts"} {
		t.Run(scenario, func(t *testing.T) {
			root := archiveScratch(t)
			dir, err := openPrivateMediaDirectory(root)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			target := filepath.Join(root, "recovered")
			data, report := plain.Bytes(), expected
			work, cancel := context.WithCancel(ctx)
			defer cancel()
			switch scenario {
			case "competing":
				if err = os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				cancel()
			case "truncated":
				data = data[:len(data)-2048]
			case "counts":
				report.Links++
			}
			err = stageVerifiedCopy(work, root, dir, tar.NewReader(bytes.NewReader(data)), report)
			if err == nil {
				t.Fatal("published incomplete or conflicting copy")
			}
			if scenario == "competing" {
				if !errors.Is(err, os.ErrExist) {
					t.Fatal("did not reach no-replace publication", err)
				}
				requireEmptyScratch(t, target)
			} else if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("partial copy published", err)
			}
		})
	}
}
