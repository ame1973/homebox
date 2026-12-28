package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyMediaRequiresSnapshotAndPrivateObjectDirectory(t *testing.T) {
	directory := privateDirectory(t)
	path := filepath.Join(directory, "current.sqlite")
	if _, err := invoke(t, "db", "migrate", "--database", path); err != nil {
		t.Fatal(err)
	}
	result, err := invoke(t, "db", "snapshot", "--database", path, "--confirm", "DATABASE_ONLY")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := result["snapshot_path"].(string)
	objects := privateDirectory(t)
	args := []string{"db", "verify-media", "--snapshot", snapshot, "--objects", objects}
	counts, err := invoke(t, args...)
	if err != nil || len(counts) != 3 || counts["original_references"] != float64(0) || counts["thumbnail_references"] != float64(0) || counts["owner_links"] != float64(0) {
		t.Fatal("empty snapshot report", counts, err)
	}
	alias := filepath.Join(directory, "alias")
	if err = os.Symlink(objects, alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(directory, "missing")
	for _, invalid := range [][]string{
		args[:4], {"db", "verify-media", "--objects", objects},
		{"db", "verify-media", "--snapshot", path, "--objects", objects},
		{"db", "verify-media", "--snapshot", snapshot, "--objects", missing},
		{"db", "verify-media", "--snapshot", snapshot, "--objects", alias},
		append(args, "--allow-legacy"), append(args, "--timeout", "0"),
	} {
		var stdout, stderr bytes.Buffer
		err := run(t.Context(), invalid, &stdout, &stderr)
		if err == nil || stdout.Len() != 0 || bytes.Contains([]byte(err.Error()+stderr.String()), []byte(directory)) {
			t.Fatal("invalid request exposed private data or reported success")
		}
	}
	if _, err = os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created missing object directory", err)
	}
	if err = os.Chmod(objects, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke(t, args...); err == nil {
		t.Fatal("accepted permissive object directory")
	}
	if err = os.Chmod(objects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(snapshot+".sha256", []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = invoke(t, args...); err == nil {
		t.Fatal("accepted invalid snapshot marker")
	}
}

func TestDatabaseOnlySnapshotCommand(t *testing.T) {
	directory := privateDirectory(t)
	path := filepath.Join(directory, "current.sqlite")
	args := []string{"db", "snapshot", "--database", path, "--confirm", "DATABASE_ONLY"}
	if _, err := invoke(t, args...); err == nil {
		t.Fatal("a missing database was accepted")
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
		t.Fatal("snapshot initialized a missing source", err)
	}
	if _, err := invoke(t, "db", "migrate", "--database", path); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]string{
		args[:4], {"db", "snapshot", "--confirm", "DATABASE_ONLY"},
		{"db", "snapshot", "--database", path, "--confirm", "yes"},
		append(args, "--backup-dir", directory), append(args, "--allow-legacy"),
		append(args, "--timeout", "0"), append(args, "unexpected"),
	} {
		var stdout, stderr bytes.Buffer
		if err := run(t.Context(), invalid, &stdout, &stderr); err == nil || stdout.Len() != 0 {
			t.Fatal("invalid snapshot request reported success", invalid, err)
		}
	}
	root := filepath.Join(directory, "migration-backups")
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid request created snapshot output", err)
	}
	var previous string
	for range 2 {
		result, err := invoke(t, args...)
		if err != nil || result["scope"] != "database_only" || result["encrypted"] != false || result["media_files_included"] != false || result["media_rows"] != float64(0) {
			t.Fatal("unexpected scope", result, err)
		}
		snapshot := result["snapshot_path"].(string)
		if snapshot == previous || filepath.Dir(filepath.Dir(snapshot)) != root {
			t.Fatal("snapshot not isolated")
		}
		for _, file := range []string{snapshot, snapshot + ".sha256"} {
			info, err := os.Lstat(file)
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatal("snapshot permissions", err)
			}
		}
		checksum := result["snapshot_sha256"].(string)
		digest, err := hex.DecodeString(checksum)
		if err != nil || len(digest) != 32 {
			t.Fatal("invalid digest", err)
		}
		marker, err := os.ReadFile(snapshot + ".sha256")
		if err != nil || string(marker) != checksum+"  "+filepath.Base(snapshot)+"\n" {
			t.Fatal("marker mismatch", err)
		}
		if _, err := invoke(t, "db", "snapshot", "--database", snapshot, "--confirm", "DATABASE_ONLY"); err == nil {
			t.Fatal("accepted a saved snapshot as a live source")
		}
		if _, err := os.Lstat(snapshot + ".lock"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("opened the snapshot for mutation", err)
		}
		for _, saved := range []string{previous, snapshot} {
			if saved != "" {
				verified, err := invoke(t, "db", "verify-snapshot", "--snapshot", saved)
				if err != nil || verified["verified"] != true {
					t.Fatal("snapshot verification", err)
				}
			}
		}
		previous = snapshot
	}
}
