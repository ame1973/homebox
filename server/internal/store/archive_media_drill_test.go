//go:build linux

package store

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"testing"

	"golang.org/x/sys/unix"
	"homebox/internal/mediaimage"
)

// Only for the small, verified synthetic fixture. The caller has consumed
// the database member and opened fresh storage in a disposable recovery workspace.
func recoverFixtureObjects(t *testing.T, reader *tar.Reader, storage *mediaStorage) {
	t.Helper()
	marker, err := reader.Next()
	if err != nil || marker.Name != "db/homebox.sqlite.sha256" || marker.Typeflag != tar.TypeReg {
		t.Fatal("missing fixture checksum", err)
	}
	for range 4 {
		h, err := reader.Next()
		if err != nil || h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > 1<<20 {
			t.Fatal("unexpected fixture object", err)
		}
		data, err := io.ReadAll(reader)
		key := mediaObjectKey(sha256.Sum256(data))
		if err != nil || h.Name != "objects/"+key {
			t.Fatal("fixture object digest mismatch", err)
		}
		// Derive every name from the bytes. Never install an archived owner
		// marker, reuse a source path or replace a destination entry.
		fd, err := unix.Openat(int(storage.objects.Fd()), key, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o400)
		if err != nil {
			t.Fatal(err)
		}
		file := os.NewFile(uintptr(fd), "drill-object")
		_, err = file.Write(data)
		if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if h, err := reader.Next(); err != nil || h.Name != "manifest.json" || h.Typeflag != tar.TypeReg {
		t.Fatal("unexpected fixture membership", err)
	}
	if _, err := reader.Next(); !errors.Is(err, io.EOF) {
		t.Fatal("unexpected trailing member", err)
	}
	if err := storage.objects.Sync(); err != nil {
		t.Fatal(err)
	}
}

func checkRecoveredMedia(t *testing.T, ctx context.Context, storage *mediaStorage, auth *Auth, token, itemID string) {
	t.Helper()
	if err := storage.validate(ctx); err != nil {
		t.Fatal(err)
	}
	library, err := NewMediaLibrary(auth)
	if err != nil {
		t.Fatal(err)
	}
	if page, err := library.PageOwnerLinks(ctx, "", "item", itemID, "", 10); !errors.Is(err, ErrAuthentication) || page.Data != nil {
		t.Fatal("unauthenticated recovery lookup was not rejected", err)
	}
	page, err := library.Page(ctx, token, "", 10)
	if err != nil || len(page.Data) != 2 || page.NextCursor != nil {
		t.Fatal("unexpected recovered library", err)
	}
	var shared string
	for _, media := range page.Data {
		retained, err := loadMedia(ctx, storage.store.db, media.ID)
		if err != nil || retained.thumbnail == nil || retained.SHA256 != media.SHA256 || media.Verification != "verified" {
			t.Fatal("missing recovered media or thumbnail claim", err)
		}
		// Private thumbnail claims do not authorize a public stream.
		if media.ThumbSHA256 != nil || media.ThumbURL != nil {
			t.Fatal("unexpected public thumbnail fields")
		}
		if _, raw, err := library.ReadOriginal(ctx, "", media.ID); !errors.Is(err, ErrAuthentication) || raw != nil {
			t.Fatal("anonymous original access", err)
		}
		current, raw, err := library.ReadOriginal(ctx, token, media.ID)
		if err != nil || current != media || int64(len(raw)) != media.Bytes {
			t.Fatal("recovered original did not pass authenticated read", err)
		}
		thumb := retained.thumbnail
		decodeFixtureObject(t, ctx, storage.objects, media.SHA256, media.MIMEType, media.Bytes, media.Width, media.Height)
		decodeFixtureObject(t, ctx, storage.objects, thumb.SHA256, "image/jpeg", thumb.Bytes, thumb.Width, thumb.Height)
		links, err := library.PageMediaLinks(ctx, token, media.ID, "", 10)
		if err != nil || links.NextCursor != nil {
			t.Fatal("incomplete recovered membership", err)
		}
		switch media.MIMEType {
		case "image/png":
			if shared != "" || len(links.Data) != 3 {
				t.Fatal("unexpected shared image membership")
			}
			shared = media.ID
		case "image/jpeg":
			if len(links.Data) != 0 {
				t.Fatal("unlinked image acquired an owner")
			}
		default:
			t.Fatal("unexpected fixture type")
		}
	}
	for kind, id := range map[string]string{"item": itemID, "unit": "unit", "location": "target"} {
		links, err := library.PageOwnerLinks(ctx, token, kind, id, "", 10)
		if err != nil || links.NextCursor != nil || len(links.Data) != 1 {
			t.Fatal("missing recovered owner link", kind, err)
		}
		link := links.Data[0]
		if link.OwnerType != kind || link.OwnerID != id || link.MediaID != shared || link.Media.ID != shared {
			t.Fatal("wrong recovered image or owner", kind)
		}
	}
}

func decodeFixtureObject(t *testing.T, ctx context.Context, dir *os.File, digest, mime string, size, width, height int64) {
	t.Helper()
	if err := checkSnapshotObject(ctx, dir, digest, size); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Openat(int(dir.Fd()), "sha256-"+digest, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "recovered-fixture")
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	sum := sha256.Sum256(data)
	if err = errors.Join(err, file.Close()); err != nil || int64(len(data)) != size || hex.EncodeToString(sum[:]) != digest {
		t.Fatal("unexpected recovered media bytes", err)
	}
	decoded, err := mediaimage.Sanitize(ctx, data, mime, io.Discard, mediaimage.Limits{Dimension: 64, Pixels: 4096})
	if err != nil || decoded.MIMEType != mime || int64(decoded.Width) != width || int64(decoded.Height) != height {
		t.Fatal("recovered image did not decode as claimed", err)
	}
}
