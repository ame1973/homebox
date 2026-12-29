package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCopyArchiveOnlyPublishesPinnedBytes(t *testing.T) {
	source, target := privateTempDir(t), privateTempDir(t)
	path := filepath.Join(source, "package.tar.gpg")
	output := filepath.Join(target, "recovery.tar.gpg")
	data := bytes.Repeat([]byte{0x42}, (1<<20)+7)
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(path, data, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "other"), []byte("not part of the handoff"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CopyRecoveryArchive(ctx, path, digest, target); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, bad := range []string{"", strings.ToUpper(digest), strings.Repeat("0", 64)} {
		if err := CopyRecoveryArchive(t.Context(), path, bad, target); err == nil {
			t.Fatal("untrusted digest accepted")
		}
	}
	requireEmptyScratch(t, target)
	if err := CopyRecoveryArchive(t.Context(), path, digest, target); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(target); err != nil || len(files) != 1 || files[0].Name() != filepath.Base(output) {
		t.Fatal("expected only the ciphertext", err)
	}
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	copyInfo, err := os.Lstat(output)
	if err != nil || !copyInfo.Mode().IsRegular() || copyInfo.Mode().Perm() != 0o600 || os.SameFile(original, copyInfo) {
		t.Fatal("unsafe output", err)
	}
	if err = CopyRecoveryArchive(t.Context(), path, digest, target); !errors.Is(err, os.ErrExist) {
		t.Fatal("existing target not rejected", err)
	}
	got, err := os.ReadFile(output)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("wrong bytes", err)
	}
	got[0] ^= 1
	if err := os.WriteFile(output, got, 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := privateTempDir(t)
	if err := CopyRecoveryArchive(t.Context(), output, digest, fresh); !errors.Is(err, errInvalidArchive) {
		t.Fatal("damaged copy accepted", err)
	}
	requireEmptyScratch(t, fresh)
	if saved, err := os.ReadFile(path); err != nil || !bytes.Equal(saved, data) {
		t.Fatal("source changed", err)
	}
}

func TestCopyArchiveRejectsUnsafePaths(t *testing.T) {
	data := []byte("fixture")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	for _, name := range []string{"suffix", "source link", "hard link", "loose source", "loose destination", "target alias", "occupied", "locked"} {
		t.Run(name, func(t *testing.T) {
			source, dir := privateTempDir(t), privateTempDir(t)
			path, dest := filepath.Join(source, "source.tar.gpg"), dir
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.WriteFile(path, data, 0o600))
			switch name {
			case "suffix":
				must(os.Rename(path, path+".key"))
				path += ".key"
			case "source link":
				must(os.Symlink(path, path+".tar.gpg"))
				path += ".tar.gpg"
			case "hard link":
				must(os.Link(path, path+".other"))
			case "loose source":
				must(os.Chmod(path, 0o640))
			case "loose destination":
				must(os.Chmod(dir, 0o750))
			case "target alias":
				dest = filepath.Join(source, "alias")
				must(os.Symlink(dir, dest))
			case "occupied":
				must(os.WriteFile(filepath.Join(dir, "existing"), data, 0o600))
			case "locked":
				lock, err := os.Open(dir)
				must(err)
				defer lock.Close()
				must(unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB))
			}
			if err := CopyRecoveryArchive(t.Context(), path, digest, dest); err == nil {
				t.Fatal("unsafe copy accepted")
			}
			if name == "occupied" {
				if saved, err := os.ReadFile(filepath.Join(dir, "existing")); err != nil || !bytes.Equal(saved, data) {
					t.Fatal("existing file changed", err)
				}
				if _, err := os.Lstat(filepath.Join(dir, "recovery.tar.gpg")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unexpected publication", err)
				}
			} else {
				requireEmptyScratch(t, dir)
			}
		})
	}
}
