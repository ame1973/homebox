//go:build linux

package store

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func exercisePreparedDrill(t *testing.T, ctx context.Context, base string) {
	t.Helper()
	checkpoint := filepath.Join(base, drillDatabase)
	path := filepath.Join(base, "drill", drillDatabase)
	checkStagedAccess(t, checkpoint)
	before, err := hashFile(ctx, checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	for _, reopened := range []bool{false, true} {
		db, err := Open(ctx, Config{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		storage := testMediaStorage(t, db)
		checkRecoveredHoldings(t, ctx, db, storage, reopened)
		if err := errors.Join(storage.Close(), db.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := hashFile(ctx, checkpoint); err != nil || before != after {
		t.Fatal("writes changed the checkpoint", err)
	}
	if media, err := VerifySnapshotMedia(ctx, checkpoint, filepath.Join(base, "objects")); err != nil || media != (SnapshotMediaReport{Originals: 2, Thumbnails: 2, Links: 3}) {
		t.Fatal("checkpoint objects changed or shared a runtime inode", err)
	}
	checkStagedAccess(t, checkpoint)
}

func TestDrillMemberRejectsUnsafeSourceAndExistingTarget(t *testing.T) {
	data := []byte("private test object")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	name := "sha256-" + digest
	for _, scenario := range []string{"symlink", "hardlink", "changed", "collision"} {
		t.Run(scenario, func(t *testing.T) {
			srcPath, dstPath := archiveScratch(t), archiveScratch(t)
			src, err := openPrivateMediaDirectory(srcPath)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			dst, err := openPrivateMediaDirectory(dstPath)
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()
			input, output := filepath.Join(srcPath, name), filepath.Join(dstPath, name)
			fixture := bytes.Clone(data)
			if scenario == "changed" {
				fixture[0] ^= 1
			}
			if scenario == "symlink" {
				if err = os.WriteFile(input+".other", fixture, 0o400); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(input+".other", input)
			} else {
				err = os.WriteFile(input, fixture, 0o400)
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "hardlink" {
				if err = os.Link(input, input+".alias"); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "collision" {
				if err = os.WriteFile(output, []byte("existing"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = copyDrillMember(t.Context(), src, dst, name, digest, int64(len(data))); err == nil {
				t.Fatal("accepted unsafe copy")
			}
			if scenario == "collision" {
				if got, err := os.ReadFile(output); err != nil || string(got) != "existing" {
					t.Fatal("replaced competing object", err)
				}
			}
		})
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
			err = stageVerifiedCopy(work, root, dir, tar.NewReader(bytes.NewReader(data)), report, prepareDrill)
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

func checkDockerDrillBinding(t *testing.T, ctx context.Context, path string) {
	t.Helper()
	db, err := Open(ctx, Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	instance, err := mediaInstance(ctx, db.db)
	if err != nil {
		t.Fatal(err)
	}
	root := path + ".media"
	for role, dir := range map[string]string{"root": root, "objects": filepath.Join(root, "objects"), "staging": filepath.Join(root, "staging")} {
		marker, err := os.ReadFile(filepath.Join(dir, mediaOwnerName))
		if err != nil || !bytes.Equal(marker, mediaOwnerBytes(instance, "/data/homebox.sqlite", db.fileID, role)) {
			t.Fatalf("incorrect Docker %s binding: %v", role, err)
		}
	}
	if storage, err := db.openMediaStorage(ctx); !errors.Is(err, ErrUnsafePath) || storage != nil {
		t.Fatal("Docker-bound storage must not open at the host path", err)
	}
}
