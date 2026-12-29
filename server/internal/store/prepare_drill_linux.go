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

	"golang.org/x/sys/unix"
)

// PrepareRecoveryDrill publishes an independent writable copy alongside a
// read-only checkpoint. The input is always a verified archive, not an
// arbitrary database or a previously staged directory. Docker selects the
// fixed Compose path for the new markers, never a host output location.
func PrepareRecoveryDrill(ctx context.Context, path, digest, scratch string, docker bool, decrypt ArchiveDecrypt) (RecoveryArchiveReport, error) {
	mode := prepareDrill
	if docker {
		mode = prepareDockerDrill
	}
	return processRecoveryArchive(ctx, path, digest, scratch, decrypt, mode)
}

const drillDatabase = "homebox.sqlite"

// Use independent files, never hard links. Every input must be a read-only
// checkpoint member and every output must be newly created.
func copyDrillMember(ctx context.Context, src, dst *os.File, name, digest string, size int64) (_ privateFileIdentity, finalErr error) {
	var zero privateFileIdentity
	mode := uint32(0o400)
	if name == drillDatabase {
		mode = 0o600
	} else if name != "sha256-"+digest || !validMediaDigest(digest) || size <= 0 || size > maxMediaFileBytes {
		return zero, ErrUnsafePath
	}
	fd, err := unix.Openat(int(src.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return zero, err
	}
	input := os.NewFile(uintptr(fd), "checkpoint-member")
	defer func() { finalErr = errors.Join(finalErr, input.Close()) }()
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0o7777 != 0o400 || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) || st.Size <= 0 ||
		(name == drillDatabase && st.Size > maxAccessDrillDatabase) || (size != 0 && st.Size != size) {
		return zero, ErrUnsafePath
	}
	out, err := unix.Openat(int(dst.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		return zero, err
	}
	output := os.NewFile(uintptr(out), "drill-member")
	defer func() { finalErr = errors.Join(finalErr, output.Close()) }()
	hash := sha256.New()
	if err = copyArchiveBytes(ctx, io.MultiWriter(output, hash), input, st.Size); err != nil {
		return zero, err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return zero, errInvalidArchive
	}
	if err = output.Sync(); err != nil {
		return zero, err
	}
	var written unix.Stat_t
	if err = unix.Fstat(out, &written); err != nil || written.Mode&0o7777 != mode || written.Size != st.Size || written.Nlink != 1 {
		return zero, ErrUnsafePath
	}
	if err = requireRecoveryName(dst, name, &written); err != nil {
		return zero, err
	}
	return openedPrivateFileIdentity(output)
}

func buildRecoveryDrill(ctx context.Context, tx *sql.Tx, checkpoint, source *os.File, base, scratch, digest string, docker bool) (finalErr error) {
	instance, err := mediaInstance(ctx, tx)
	if err != nil {
		return err
	}
	dir, err := newRecoveryDirectory(checkpoint, "drill")
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, dir.Close()) }()
	identity, err := copyDrillMember(ctx, checkpoint, dir, drillDatabase, digest, 0)
	if err != nil {
		return err
	}
	// Bind only the newly created inode to the exact path the service will
	// open. All filesystem operations stay under the private workspace.
	finalPath := filepath.Join(scratch, "recovered", "drill", drillDatabase)
	if docker {
		finalPath = "/data/" + drillDatabase
	}
	root, err := newRecoveryDirectory(dir, drillDatabase+".media")
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, root.Close()) }()
	if err = ensureMediaOwner(ctx, root, mediaOwnerBytes(instance, finalPath, identity, "root"), false); err != nil {
		return err
	}
	var objects *os.File
	for _, role := range []string{"staging", "objects"} {
		child, err := newRecoveryDirectory(root, role)
		if err != nil {
			return err
		}
		defer func() { finalErr = errors.Join(finalErr, child.Close()) }()
		if err = ensureMediaOwner(ctx, child, mediaOwnerBytes(instance, finalPath, identity, role), false); err != nil {
			return err
		}
		if role == "objects" {
			objects = child
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT sha256,bytes FROM media UNION SELECT sha256,bytes FROM media_thumbnails ORDER BY sha256`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var claim string
		var size int64
		if err = rows.Scan(&claim, &size); err != nil {
			return err
		}
		if _, err = copyDrillMember(ctx, source, objects, "sha256-"+claim, claim, size); err != nil {
			return err
		}
		if err = checkSnapshotObject(ctx, objects, claim, size); err != nil {
			return err
		}
	}
	if err = errors.Join(rows.Err(), rows.Close(), objects.Sync(), root.Sync(), dir.Sync(), checkpoint.Sync()); err != nil {
		return err
	}
	path := filepath.Join(base, "drill")
	if err = errors.Join(requireMediaDirectoryBinding(path, dir), requireMediaDirectoryBinding(filepath.Join(path, drillDatabase+".media"), root)); err != nil {
		return err
	}
	if actual, err := hashFile(ctx, filepath.Join(path, drillDatabase)); err != nil || actual != digest {
		return errors.Join(errInvalidArchive, err)
	}
	return ctx.Err()
}
