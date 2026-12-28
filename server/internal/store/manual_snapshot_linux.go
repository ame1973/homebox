//go:build linux

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// DatabaseSnapshot describes a private local SQLite copy, never an archive.
// Counts describe database records, not the presence or integrity of files.
type DatabaseSnapshot struct {
	Path                string `json:"snapshot_path"`
	SHA256              string `json:"snapshot_sha256"`
	SchemaVersion       int    `json:"schema_version"`
	MediaRows           int64  `json:"media_rows"`
	PendingMediaObjects int64  `json:"pending_media_objects"`
}

// CreateDatabaseSnapshot opens its own offline owner. Never borrow a running
// server's handle: the exclusive lock must cover preflight through verification.
func CreateDatabaseSnapshot(ctx context.Context, database string, reserve uint64) (DatabaseSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return DatabaseSnapshot{}, err
	}
	if database == "" || database == ":memory:" || strings.HasPrefix(database, "file:") {
		return DatabaseSnapshot{}, ErrUnsafePath
	}
	path, err := filepath.Abs(database)
	if err != nil {
		return DatabaseSnapshot{}, err
	}
	// Opening an existing snapshot as a live store would change its journal
	// mode and invalidate the saved checksum. Fail before touching the lock.
	if _, err = os.Lstat(path + ".sha256"); !errors.Is(err, os.ErrNotExist) {
		return DatabaseSnapshot{}, errors.Join(ErrUnsafePath, err)
	}
	// Reject aliases before SQLite can open a different set of sidecars.
	if _, err = databaseFileBytes(ctx, path); err != nil {
		return DatabaseSnapshot{}, err
	}
	var lock unix.Stat_t
	if err = unix.Lstat(path+".lock", &lock); err == nil {
		if lock.Mode&unix.S_IFMT != unix.S_IFREG || lock.Nlink != 1 {
			return DatabaseSnapshot{}, ErrUnsafePath
		}
	} else if !errors.Is(err, unix.ENOENT) {
		return DatabaseSnapshot{}, err
	}
	s, err := Open(ctx, Config{Path: path})
	if err != nil {
		return DatabaseSnapshot{}, err
	}
	result, err := s.localSnapshot(ctx, reserve)
	if err = errors.Join(err, s.Close()); err != nil {
		return DatabaseSnapshot{}, err
	}
	return result, nil
}

func (s *Store) localSnapshot(ctx context.Context, reserve uint64) (DatabaseSnapshot, error) {
	if err := s.requireMediaDatabaseIdentity(); err != nil {
		return DatabaseSnapshot{}, err
	}
	result := DatabaseSnapshot{SchemaVersion: s.report.To}
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM media),
		(SELECT count(*) FROM media_pending_objects)`).Scan(&result.MediaRows, &result.PendingMediaObjects); err != nil {
		return DatabaseSnapshot{}, err
	}
	bytes, err := databaseBytes(ctx, s.db)
	if err != nil {
		return DatabaseSnapshot{}, err
	}
	if reserve == 0 {
		reserve = defaultReserveBytes
	}
	parent := filepath.Dir(s.path)
	if err = requireSpace(parent, bytes, reserve); err != nil {
		return DatabaseSnapshot{}, err
	}
	// Keep outputs within the private tree excluded from the web root. Never
	// follow a pre-existing link to another directory or reuse a previous run.
	root := filepath.Join(parent, "migration-backups")
	if err = os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return DatabaseSnapshot{}, err
	}
	var dir unix.Stat_t
	if err = unix.Lstat(root, &dir); err != nil || dir.Mode&unix.S_IFMT != unix.S_IFDIR || dir.Mode&0o7777 != 0o700 || dir.Uid != uint32(os.Geteuid()) {
		return DatabaseSnapshot{}, errors.Join(ErrUnsafePath, err)
	}
	if resolved, err := privateDir(root); err != nil || resolved != root {
		return DatabaseSnapshot{}, errors.Join(ErrUnsafePath, err)
	}
	if err = requireSpace(root, bytes, reserve); err != nil {
		return DatabaseSnapshot{}, err
	}
	directory, err := os.MkdirTemp(root, "database-only-*")
	if err != nil {
		return DatabaseSnapshot{}, err
	}
	result.Path, result.SHA256, err = s.snapshot(ctx, directory)
	if err != nil {
		return DatabaseSnapshot{}, err
	}
	if err = errors.Join(syncDirectory(root), syncDirectory(parent)); err != nil {
		return DatabaseSnapshot{}, err
	}
	if err = VerifySnapshot(ctx, result.Path); err != nil {
		return DatabaseSnapshot{}, err
	}
	if err = s.requireMediaDatabaseIdentity(); err != nil {
		return DatabaseSnapshot{}, err
	}
	return result, nil
}
