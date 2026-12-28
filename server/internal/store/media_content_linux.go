//go:build linux

package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"homebox/internal/mediaimage"

	"golang.org/x/sys/unix"
)

type originalClaim struct {
	instance string
	media    Media
}

func (library *MediaLibrary) originalClaim(ctx context.Context, token, id string) (originalClaim, error) {
	return readDomainAfterActivity(ctx, library.auth, token, func(tx *sql.Tx) (originalClaim, error) {
		value, err := loadMedia(ctx, tx, id)
		if err != nil {
			return originalClaim{}, err
		}
		if value.Verification != "verified" {
			return originalClaim{}, ErrNotFound
		}
		if value.storageKey != "sha256-"+value.SHA256 || value.Bytes > mediaimage.MaxInputBytes {
			return originalClaim{}, errMediaObjectInvalid
		}
		instance, err := mediaInstance(ctx, tx)
		return originalClaim{instance, publicMedia(value)}, err
	})
}

// ReadOriginal checks a private copy, never a pathname that the caller could
// reopen after verification. Callers must bound admission through delivery.
// Leave SQLite free during decoding so concurrent logout can revoke access.
func (library *MediaLibrary) ReadOriginal(ctx context.Context, token, id string) (Media, []byte, error) {
	if !validDomainID(id) {
		return Media{}, nil, ErrDomainInput
	}
	claim, err := library.originalClaim(ctx, token, id)
	if err != nil {
		return Media{}, nil, err
	}
	raw, err := library.auth.store.readOriginalBytes(ctx, claim)
	if err != nil {
		return Media{}, nil, err
	}
	current, err := library.originalClaim(ctx, token, id)
	if err != nil {
		return Media{}, nil, err
	}
	if current != claim {
		return Media{}, nil, ErrRevisionConflict
	}
	return claim.media, raw, nil
}

// Do not initialize storage, adopt directories, run recovery or generate files.
func (s *Store) readOriginalBytes(ctx context.Context, claim originalClaim) (_ []byte, finalErr error) {
	path := s.path + ".media"
	root, err := openPrivateMediaDirectory(path)
	if err != nil {
		return nil, err
	}
	defer func() { finalErr = errors.Join(finalErr, root.Close()) }()
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Openat(int(root.Fd()), "objects", flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	objects := os.NewFile(uintptr(fd), "private-objects")
	defer func() { finalErr = errors.Join(finalErr, objects.Close()) }()
	check := func() error {
		if err := s.requireMediaDatabaseIdentity(); err != nil {
			return err
		}
		for _, scope := range []struct {
			dir        *os.File
			path, role string
		}{{root, path, "root"}, {objects, filepath.Join(path, "objects"), "objects"}} {
			var st unix.Stat_t
			if unix.Fstat(int(scope.dir.Fd()), &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0o7777 != 0o700 {
				return ErrUnsafePath
			}
			if err := requireMediaDirectoryBinding(scope.path, scope.dir); err != nil {
				return err
			}
			if err := readMediaOwnerFile(scope.dir, mediaOwnerName, mediaOwnerBytes(claim.instance, s.path, s.fileID, scope.role), false); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	if err = check(); err != nil {
		return nil, err
	}
	m := claim.media
	key := "sha256-" + m.SHA256
	var st unix.Stat_t
	if unix.Fstatat(fd, key, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size != m.Bytes || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) || st.Mode&0o7777 != 0o400 && st.Mode&0o7777 != 0o600 {
		return nil, errMediaObjectInvalid
	}
	objectFD, err := unix.Openat(fd, key, flags, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(objectFD), "private-original")
	defer func() { finalErr = errors.Join(finalErr, file.Close()) }()
	unchanged := func() bool {
		var actual unix.Stat_t
		return unix.Fstat(objectFD, &actual) == nil && sameMediaFile(st, actual) && actual.Ctim == st.Ctim && requireRecoveryName(objects, key, &st) == nil
	}
	if !unchanged() {
		return nil, errMediaObjectInvalid
	}
	raw := make([]byte, m.Bytes)
	if _, err = io.ReadFull(file, raw); err != nil {
		return nil, errMediaObjectInvalid
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != m.SHA256 || mediaimage.CheckStored(ctx, raw, m.MIMEType, m.Width, m.Height) != nil || !unchanged() {
		return nil, errMediaObjectInvalid
	}
	return raw, check()
}
