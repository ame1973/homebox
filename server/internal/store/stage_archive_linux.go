//go:build linux

package store

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// StageRecoveryArchive retains a private, unencrypted checkpoint and objects
// in a new directory. It never opens a live Store or adopts storage markers.
func StageRecoveryArchive(ctx context.Context, path, digest, scratch string, decrypt ArchiveDecrypt) (RecoveryArchiveReport, error) {
	return processRecoveryArchive(ctx, path, digest, scratch, decrypt, stageCheckpoint)
}

func newRecoveryDirectory(parent *os.File, name string) (*os.File, error) {
	fd := int(parent.Fd())
	if err := unix.Mkdirat(fd, name, 0o700); err != nil {
		return nil, err
	}
	child, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(child), "recovery-directory")
	var st unix.Stat_t
	if err = unix.Fstat(child, &st); err != nil || st.Mode&0o7777 != 0o700 || st.Uid != uint32(os.Geteuid()) {
		return nil, errors.Join(ErrUnsafePath, err, dir.Close())
	}
	return dir, nil
}

func writeRecoveryMember(ctx context.Context, dir *os.File, name string, src io.Reader, size int64) error {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_WRONLY|unix.O_CLOEXEC, 0o400)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "recovery-member")
	err = copyArchiveBytes(ctx, file, src, size)
	return errors.Join(err, file.Sync(), file.Close())
}

// The first pass already compared the complete canonical archive. Replay only
// the anonymous verified bytes, never a reopened input or operator pathname.
func stageVerifiedCopy(ctx context.Context, scratch string, root *os.File, reader *tar.Reader, expected RecoveryArchiveReport, mode archiveMode) (finalErr error) {
	if err := requireMediaDirectoryBinding(scratch, root); err != nil {
		return err
	}
	partial := ".partial-" + rand.Text()
	dir, err := newRecoveryDirectory(root, partial)
	if err != nil {
		return err
	}
	// Failed attempts remain private for operator inspection. Never recursively
	// remove a directory that might have been replaced or acquired other files.
	defer func() { finalErr = errors.Join(finalErr, dir.Close()) }()
	objects, err := newRecoveryDirectory(dir, "objects")
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, objects.Close()) }()
	const database = "homebox.sqlite"
	var digest string
	err = resetArchiveCopy(ctx, reader, expected.Inventory, func(data []byte) error {
		sum := sha256.Sum256(data)
		digest = hex.EncodeToString(sum[:])
		marker := []byte(digest + "  " + database + "\n")
		if err := writeRecoveryMember(ctx, dir, database+".sha256", bytes.NewReader(marker), int64(len(marker))); err != nil {
			return err
		}
		return writeRecoveryMember(ctx, dir, database, bytes.NewReader(data), int64(len(data)))
	})
	if err != nil {
		return err
	}
	if h, err := reader.Next(); err != nil || h.Name != "db/homebox.sqlite.sha256" || h.Size > 512 {
		return errInvalidArchive
	}
	for i := 0; ; i++ {
		h, err := reader.Next()
		if err != nil || h.Typeflag != tar.TypeReg || h.Size <= 0 {
			return errInvalidArchive
		}
		if h.Name == "manifest.json" {
			if h.Size > maxArchiveManifest {
				return errInvalidArchive
			}
			if _, err = reader.Next(); !errors.Is(err, io.EOF) {
				return errInvalidArchive
			}
			break
		}
		claim, ok := strings.CutPrefix(h.Name, "objects/sha256-")
		if !ok || !validMediaDigest(claim) || h.Size > maxMediaFileBytes || i >= maxArchiveObjects {
			return errInvalidArchive
		}
		if err = writeRecoveryMember(ctx, objects, "sha256-"+claim, reader, h.Size); err != nil {
			return err
		}
	}
	if err = errors.Join(objects.Sync(), dir.Sync()); err != nil {
		return err
	}
	base := filepath.Join(scratch, partial)
	path, objectPath := filepath.Join(base, database), filepath.Join(base, "objects")
	bound := func() error {
		return errors.Join(requireMediaDirectoryBinding(scratch, root), requireMediaDirectoryBinding(base, dir), requireMediaDirectoryBinding(objectPath, objects))
	}
	if err = bound(); err != nil {
		return err
	}
	media, err := withSnapshotMedia(ctx, path, objectPath, func(tx *sql.Tx, _ *os.File, verifiedPath string, _ int) error {
		if actual, err := hashFile(ctx, verifiedPath); err != nil || actual != digest {
			return errors.Join(errInvalidArchive, err)
		}
		inventory, err := checkRecoveryInventory(ctx, tx)
		if err != nil || inventory != expected.Inventory {
			return errors.Join(ErrDomainState, err)
		}
		if mode.writableDrill() {
			return buildRecoveryDrill(ctx, tx, dir, objects, base, scratch, digest, mode == prepareDockerDrill)
		}
		return nil
	})
	if err != nil || media != expected.SnapshotMediaReport {
		return errors.Join(errInvalidArchive, err)
	}
	if err = errors.Join(bound(), ctx.Err()); err != nil {
		return err
	}
	fd := int(root.Fd())
	if err = unix.Renameat2(fd, partial, fd, "recovered", unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return errors.Join(root.Sync(), requireMediaDirectoryBinding(scratch, root), requireMediaDirectoryBinding(filepath.Join(scratch, "recovered"), dir))
}
