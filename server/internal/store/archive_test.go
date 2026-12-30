package store

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchivePublicationFailsClosed(t *testing.T) {
	directory := privateTempDir(t)
	snapshot := filepath.Join(directory, "fixture.sqlite")
	output := snapshot + ".tar.gpg"
	failure := errors.New("simulated interrupted readback")
	err := PublishRecoveryArchive(t.Context(), snapshot, func(file *os.File) error {
		if _, err := file.WriteString("partial"); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
		t.Fatal("partial archive published", err)
	}
	err = PublishRecoveryArchive(t.Context(), snapshot, func(file *os.File) error {
		if _, err := file.WriteString("second"); err != nil {
			return err
		}
		return os.WriteFile(output, []byte("first"), 0o600)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatal("racing output was not rejected", err)
	}
	if saved, err := os.ReadFile(output); err != nil || string(saved) != "first" {
		t.Fatal("racing output was modified", err)
	}
}

func TestArchiveReferencedMediaAndDatabase(t *testing.T) {
	snapshot, objects, unowned := snapshotMediaFixture(t)
	extra := "sha256-" + strings.Repeat("0", 64)
	if err := os.WriteFile(filepath.Join(objects, extra), []byte("not referenced"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	if err := StreamRecoverySet(t.Context(), snapshot.Path, objects, "fixture", "build", &stream); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(&stream)
	files := map[string][]byte{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || header.Typeflag != tar.TypeReg || header.Mode != 0o600 || files[header.Name] != nil {
			t.Fatal("invalid archive member", err)
		}
		contents, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = contents
	}
	var manifest archiveManifest
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil || manifest.Schema != snapshot.SchemaVersion || manifest.Format != 1 || manifest.AppVersion != "fixture" || manifest.BuildID != "build" || manifest.Instance == "" || manifest.Epoch == "" || manifest.CreatedAt == "" {
		t.Fatal("missing archive provenance", err)
	}
	if len(files) != len(manifest.Files)+2 || files["objects/"+extra] != nil || len(files["objects/"+unowned.storageKey]) == 0 || len(files["objects/sha256-"+unowned.thumbnail.SHA256]) == 0 {
		t.Fatal("wrong archive membership")
	}
	root := filepath.Join(privateTempDir(t), "private-data")
	if err := os.MkdirAll(filepath.Join(root, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, entry := range manifest.Files {
		body := files[entry.Path]
		digest := sha256.Sum256(body)
		if int64(len(body)) != entry.Bytes || hex.EncodeToString(digest[:]) != entry.SHA256 {
			t.Fatal("manifest mismatch")
		}
		if entry.Path == "db/homebox.sqlite" {
			if entry.SHA256 != snapshot.SHA256 {
				t.Fatal("database differs from snapshot")
			}
			continue
		}
		if entry.Path != "objects/sha256-"+entry.SHA256 {
			t.Fatal("unexpected object name")
		}
		if err := os.WriteFile(filepath.Join(root, entry.Path), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"homebox.sqlite", "homebox.sqlite.sha256"} {
		if err := os.WriteFile(filepath.Join(root, name), files["db/"+name], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := VerifySnapshotMedia(t.Context(), filepath.Join(root, "homebox.sqlite"), filepath.Join(root, "objects"))
	if err != nil || got != (SnapshotMediaReport{Originals: 2, Thumbnails: 2, Links: 3}) {
		t.Fatal("recovered object set did not verify", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = StreamRecoverySet(ctx, snapshot.Path, objects, "fixture", "build", io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(objects, unowned.storageKey), filepath.Join(objects, "held")); err != nil {
		t.Fatal(err)
	}
	stream.Reset()
	if err = StreamRecoverySet(t.Context(), snapshot.Path, objects, "fixture", "build", &stream); err == nil || stream.Len() != 0 {
		t.Fatal("streamed an incomplete media set")
	}
}
