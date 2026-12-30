package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func snapshotMediaFixture(t *testing.T) (DatabaseSnapshot, string, retainedMedia) {
	t.Helper()
	ctx := t.Context()
	fixture, _ := inventoryFixture(t)
	// Keep all synthetic image output inside the disposable data directory.
	root := filepath.Join(privateTempDir(t), "private-data")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fixture.sqlite")
	if err := os.Rename(fixture.store.path, path); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auth, err := db.NewAuth(AuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	auth.now = fixture.auth.now
	library, err := NewMediaLibrary(auth)
	if err != nil {
		t.Fatal(err)
	}
	storage := testMediaStorage(t, db)
	objects := filepath.Join(storage.path, "objects")
	shared, err := storage.upload(ctx, library, fixture.token, "snapshot-shared", "image/png", privateUploadPNG(t, "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	unlinked, err := storage.upload(ctx, library, fixture.token, "snapshot-unlinked", "image/jpeg", privateUploadJPEG(t))
	if err != nil {
		t.Fatal(err)
	}
	for index, link := range []MediaLinkCreate{
		{ItemID: &fixture.quantity.ID, OwnerRevision: fixture.quantity.Revision},
		{ItemUnitID: &fixture.unit.ID, OwnerRevision: fixture.unit.Revision},
		{LocationID: testPointer("target"), OwnerRevision: 1},
	} {
		if _, err := library.Attach(ctx, fixture.token, "snapshot-link-"+string(rune('a'+index)), shared.ID, shared.Revision+int64(index), link); err != nil {
			t.Fatal(err)
		}
	}
	unowned, err := loadMedia(ctx, db.db, unlinked.ID)
	if err != nil || unowned.thumbnail == nil {
		t.Fatal("missing thumbnail fixture", err)
	}
	if completed, more, err := storage.recoverAuditedMediaBatch(ctx, 10); err != nil || more || completed != 4 {
		t.Fatal("fixture recovery", completed, more, err)
	}
	if err = errors.Join(storage.Close(), db.Close()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := CreateDatabaseSnapshot(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, objects, unowned
}

func TestSnapshotMediaChecksSharedAndUnlinkedFiles(t *testing.T) {
	ctx := t.Context()
	snapshot, objects, unowned := snapshotMediaFixture(t)
	var err error
	want := SnapshotMediaReport{Originals: 2, Thumbnails: 2, Links: 3}
	check := func(valid bool) {
		t.Helper()
		got, err := VerifySnapshotMedia(ctx, snapshot.Path, objects)
		if valid && (err != nil || got != want) || !valid && (err == nil || got != (SnapshotMediaReport{})) {
			t.Fatal("wrong verification outcome or partial result", got, err)
		}
	}
	check(true)
	for _, key := range []string{unowned.storageKey, "sha256-" + unowned.thumbnail.SHA256} {
		file := filepath.Join(objects, key)
		original, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// Keep the real fixture bytes intact and substitute only test entries.
		held := filepath.Join(objects, "held")
		if err = os.Rename(file, held); err != nil {
			t.Fatal(err)
		}
		check(false)
		for _, substitute := range []func() error{
			func() error { return os.Symlink(held, file) },
			func() error { return os.Link(held, file) },
			func() error { return os.WriteFile(file, original[:len(original)-1], 0o600) },
			func() error {
				changed := append([]byte(nil), original...)
				changed[0] ^= 1
				return os.WriteFile(file, changed, 0o600)
			},
		} {
			if err = substitute(); err != nil {
				t.Fatal(err)
			}
			check(false)
			if err = os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}
		if err = os.Rename(held, file); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
	if err = VerifySnapshot(ctx, snapshot.Path); err != nil {
		t.Fatal("verification modified the database snapshot", err)
	}
	// A valid SQLite copy with missing link projections must not pass.
	clone, err := Open(ctx, Config{Path: cloneFixtureSnapshot(t, snapshot.Path)})
	if err != nil {
		t.Fatal(err)
	}
	defer clone.Close()
	execSQL(t, clone.db, "DELETE FROM current_projections WHERE entity_type='media_link'")
	incomplete, _, err := clone.snapshot(ctx, privateTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := VerifySnapshotMedia(ctx, incomplete, objects); !errors.Is(err, errSyncMediaMetadataUncovered) || got != (SnapshotMediaReport{}) {
		t.Fatal("incomplete owner link projections passed", got, err)
	}
}

func TestSnapshotMediaRejectsUnresolvedClaimsAndPendingWork(t *testing.T) {
	ctx := t.Context()
	objects := privateTempDir(t)
	for _, state := range []string{"pending", "unverified", "verified"} {
		s := openTestStore(t)
		want := ErrSnapshotMediaClaim
		if state == "pending" {
			want = ErrSnapshotMediaPending
			execSQL(t, s.db, `INSERT INTO media_pending_objects VALUES('id','epoch',?,1,'2026','stage',1,1,1,2,1,3)`, strings.Repeat("a", 64))
		} else {
			digest := strings.Repeat("a", 64)
			key := "sha256-" + digest
			if state == "verified" {
				key = "../private"
			}
			execSQL(t, s.db, `INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at,verification)
				VALUES('claim',?,?, 'image/png',1,1,1,'2026',?)`, key, digest, state)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		snapshot, err := CreateDatabaseSnapshot(ctx, s.path, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := VerifySnapshotMedia(ctx, snapshot.Path, objects); !errors.Is(err, want) || got != (SnapshotMediaReport{}) {
			t.Fatal(state, got, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := VerifySnapshotMedia(canceled, "", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
