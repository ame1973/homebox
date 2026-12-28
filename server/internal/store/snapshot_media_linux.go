//go:build linux

package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"homebox/migrations"
)

// SnapshotMediaReport counts references, not distinct physical objects. A
// thumbnail can share its digest with another thumbnail or an original.
type SnapshotMediaReport struct {
	Originals  int64 `json:"original_references"`
	Thumbnails int64 `json:"thumbnail_references"`
	Links      int64 `json:"owner_links"`
}

var (
	ErrSnapshotMediaPending = errors.New("snapshot has pending media objects; resolve recovery before taking a new snapshot")
	ErrSnapshotMediaClaim   = errors.New("snapshot contains unverified or noncanonical media; no legacy paths were followed")
)

// VerifySnapshotMedia checks a trusted, quiescent snapshot against a separate
// private object directory. Never initialize storage, start recovery or open
// the database as a live Store (which would enable WAL).
func VerifySnapshotMedia(ctx context.Context, snapshot, objects string) (SnapshotMediaReport, error) {
	return withSnapshotMedia(ctx, snapshot, objects, nil)
}

// A consumer runs under the same read transaction and directory binding as
// verification. Its output remains provisional until this function succeeds.
func withSnapshotMedia(ctx context.Context, snapshot, objects string, consume func(*sql.Tx, *os.File, string, int) error) (report SnapshotMediaReport, finalErr error) {
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if snapshot == "" || objects == "" {
		return report, ErrUnsafePath
	}
	path, err := filepath.Abs(snapshot)
	if err != nil {
		return report, err
	}
	for _, name := range []string{filepath.Dir(path), objects} {
		absolute, err := filepath.Abs(name)
		if err != nil {
			return report, err
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil || resolved != absolute {
			return report, ErrUnsafePath
		}
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil || parent.Mode().Perm()&0o077 != 0 {
		return report, ErrUnsafePath
	}
	files := [...]string{path, path + ".sha256"}
	var before [2]unix.Stat_t
	for i, file := range files {
		if err := unix.Lstat(file, &before[i]); err != nil || before[i].Mode&unix.S_IFMT != unix.S_IFREG || before[i].Nlink != 1 {
			return report, ErrUnsafePath
		}
	}
	if err = VerifySnapshot(ctx, path); err != nil {
		return report, err
	}
	dir, err := openPrivateMediaDirectory(objects)
	if err != nil {
		return report, err
	}
	defer func() {
		finalErr = errors.Join(finalErr, dir.Close())
		if finalErr != nil {
			report = SnapshotMediaReport{}
		}
	}()
	db, err := openSQL(path, true)
	if err != nil {
		return report, err
	}
	defer func() { finalErr = errors.Join(finalErr, db.Close()) }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	all, err := migrations.Load()
	if err != nil {
		return report, err
	}
	version, ledger, err := history(ctx, tx, all)
	if err != nil {
		return report, err
	}
	if !ledger || version != len(all) {
		return report, ErrMigrationRequired
	}
	report, err = checkSnapshotMedia(ctx, tx, dir)
	if err != nil {
		return report, err
	}
	if consume != nil {
		if err = consume(tx, dir, path, version); err != nil {
			return report, err
		}
	}
	if err = requireMediaDirectoryBinding(objects, dir); err != nil {
		return report, err
	}
	if err = tx.Commit(); err != nil {
		return report, err
	}
	for i, file := range files {
		var after unix.Stat_t
		if err = unix.Lstat(file, &after); err != nil || !sameMediaFile(before[i], after) || before[i].Ctim != after.Ctim || before[i].Size != after.Size {
			return report, ErrUnsafePath
		}
	}
	return report, errors.Join(validateSidecars(path, true), ctx.Err())
}

func checkSnapshotMedia(ctx context.Context, tx *sql.Tx, dir *os.File) (SnapshotMediaReport, error) {
	var pending, unsupported bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM media_pending_objects),
		EXISTS(SELECT 1 FROM media WHERE verification <> 'verified' OR storage_key <> 'sha256-' || sha256)`).Scan(&pending, &unsupported)
	if err != nil {
		return SnapshotMediaReport{}, err
	}
	if pending {
		return SnapshotMediaReport{}, ErrSnapshotMediaPending
	}
	if unsupported {
		return SnapshotMediaReport{}, ErrSnapshotMediaClaim
	}
	coverage, err := verifySyncMediaMetadataCoverage(ctx, tx)
	if err != nil {
		return SnapshotMediaReport{}, err
	}
	// Start from all retained Media, including those with no current owner.
	rows, err := tx.QueryContext(ctx, mediaSelect)
	if err != nil {
		return SnapshotMediaReport{}, err
	}
	defer rows.Close()
	report := SnapshotMediaReport{Links: coverage.Links}
	for rows.Next() {
		value, err := scanMedia(rows)
		if err != nil {
			return SnapshotMediaReport{}, err
		}
		if err = checkSnapshotObject(ctx, dir, value.SHA256, value.Bytes); err != nil {
			return SnapshotMediaReport{}, err
		}
		report.Originals++
		if thumb := value.thumbnail; thumb != nil {
			if err = checkSnapshotObject(ctx, dir, thumb.SHA256, thumb.Bytes); err != nil {
				return SnapshotMediaReport{}, err
			}
			report.Thumbnails++
		}
	}
	if err = rows.Err(); err != nil {
		return SnapshotMediaReport{}, err
	}
	if report.Originals != coverage.Media {
		return SnapshotMediaReport{}, ErrDomainState
	}
	return report, ctx.Err()
}

func checkSnapshotObject(ctx context.Context, dir *os.File, digest string, size int64) error {
	var expected mediaStageDigest
	if !validMediaDigest(digest) {
		return ErrDomainState
	}
	if _, err := hex.Decode(expected.SHA256[:], []byte(digest)); err != nil {
		return ErrDomainState
	}
	expected.Bytes = size
	// Never use a database-provided path. Reject aliases and non-regular
	// entries before opening, even if their bytes would match the digest.
	key := mediaObjectKey(expected.SHA256)
	var before, after unix.Stat_t
	fd := int(dir.Fd())
	if err := unix.Fstatat(fd, key, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 {
		return errMediaObjectInvalid
	}
	if err := verifyMediaObject(ctx, dir, key, expected); err != nil {
		return err
	}
	if err := unix.Fstatat(fd, key, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil || !sameMediaFile(before, after) || after.Nlink != 1 || after.Size != size || after.Mode != before.Mode {
		return errMediaObjectInvalid
	}
	return ctx.Err()
}
