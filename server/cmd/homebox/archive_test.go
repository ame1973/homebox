package main

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveKeyFileRestrictions(t *testing.T) {
	dir := privateDirectory(t)
	name := filepath.Join(dir, "test.key")
	snapshotDir, objects := privateDirectory(t), privateDirectory(t)
	good := []byte(hex.EncodeToString(randBytes(t)))
	for _, data := range [][]byte{nil, good[:63], append(bytes.Clone(good), 'x'), bytes.Repeat([]byte("_"), 64), append(bytes.Clone(good), '\n', '\n')} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readArchiveKey(name, snapshotDir, objects); err == nil {
			t.Fatal("accepted invalid key")
		}
	}
	if err := os.WriteFile(name, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readArchiveKey(name, dir, objects); err == nil {
		t.Fatal("accepted a key inside the snapshot directory")
	}
	if _, err := readArchiveKey(name, snapshotDir, dir); err == nil {
		t.Fatal("accepted a key inside the object directory")
	}
	if err := os.Symlink(name, name+".alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := readArchiveKey(name+".alias", snapshotDir, objects); err == nil {
		t.Fatal("accepted symlink key")
	}
	if err := os.Chmod(name, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readArchiveKey(name, snapshotDir, objects); err == nil {
		t.Fatal("accepted readable key")
	}
}

func randBytes(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestArchiveEncryptedRoundTrip(t *testing.T) {
	if _, err := os.Stat("/usr/bin/gpg"); errors.Is(err, os.ErrNotExist) {
		t.Skip("GnuPG not installed")
	}
	t.Setenv("GNUPGHOME", privateDirectory(t))
	path := filepath.Join(privateDirectory(t), "db.sqlite")
	if _, err := invoke(t, "db", "migrate", "--database", path); err != nil {
		t.Fatal(err)
	}
	result, err := invoke(t, "db", "snapshot", "--database", path, "--confirm", "DATABASE_ONLY")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := result["snapshot_path"].(string)
	objects := privateDirectory(t)
	keyFile := filepath.Join(privateDirectory(t), "test.key")
	key := []byte(hex.EncodeToString(randBytes(t)))
	if err = os.WriteFile(keyFile, append(bytes.Clone(key), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"db", "archive", "--snapshot", snapshot, "--objects", objects, "--key-file", keyFile, "--confirm", "ENCRYPT_PRIVATE_DATA"}
	if _, err = invoke(t, args[:8]...); err == nil {
		t.Fatal("missing confirmation accepted")
	}
	result, err = invoke(t, args...)
	if err != nil || result["stream_round_trip"] != true || result["archive_path"] != snapshot+".tar.gpg" {
		t.Fatal("archive did not complete", err)
	}
	output := snapshot + ".tar.gpg"
	info, err := os.Stat(output)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("unprotected output", err)
	}
	ciphertext, err := os.ReadFile(output)
	if err != nil || bytes.Contains(ciphertext, []byte("SQLite format 3")) || bytes.Contains(ciphertext, key) {
		t.Fatal("unexpected cleartext", err)
	}
	decrypt := func(secret, data []byte) ([]byte, error) {
		cmd, closeKey, err := archiveGPG(t.Context(), secret, true)
		if err != nil {
			t.Fatal(err)
		}
		defer closeKey()
		cmd.Stdin = bytes.NewReader(data)
		return cmd.Output()
	}
	plain, err := decrypt(key, ciphertext)
	if err != nil || bytes.Contains(plain, key) {
		t.Fatal("archive content failure", err)
	}
	reader := tar.NewReader(bytes.NewReader(plain))
	header, err := reader.Next()
	if err != nil || header.Name != "db/homebox.sqlite" {
		t.Fatal("missing database", err)
	}
	data, err := io.ReadAll(reader)
	original, readErr := os.ReadFile(snapshot)
	if err != nil || readErr != nil || !bytes.Equal(data, original) {
		t.Fatal("database mismatch")
	}
	if _, err = decrypt([]byte(hex.EncodeToString(randBytes(t))), ciphertext); err == nil {
		t.Fatal("wrong key accepted")
	}
	if _, err = decrypt(key, ciphertext[:len(ciphertext)-12]); err == nil {
		t.Fatal("truncated file accepted")
	}
	if _, err = invoke(t, args...); err == nil {
		t.Fatal("overwrote existing archive")
	}
	if saved, err := os.ReadFile(output); err != nil || !bytes.Equal(saved, ciphertext) {
		t.Fatal("existing archive changed")
	}
}
