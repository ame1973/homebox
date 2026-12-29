//go:build linux

package store

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// PublishRecoveryArchive makes only verified ciphertext visible, with no
// replace or unlink of an existing name, even if encryption is interrupted.
func PublishRecoveryArchive(ctx context.Context, snapshot string, encrypt func(*os.File) error) (finalErr error) {
	return publishArchive(ctx, filepath.Dir(snapshot), filepath.Base(snapshot)+".tar.gpg", func(_ *os.File, file *os.File) error {
		return encrypt(file)
	})
}

func publishArchive(ctx context.Context, parent, name string, write func(dir, file *os.File) error) (finalErr error) {
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return ErrUnsafePath
	}
	dir, err := openPrivateMediaDirectory(parent)
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, dir.Close()) }()
	var st unix.Stat_t
	fd := int(dir.Fd())
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&0o7777 != 0o700 || st.Uid != uint32(os.Geteuid()) {
		return ErrUnsafePath
	}
	if err = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return os.ErrExist
	}
	tmp, err := unix.Openat(fd, ".", unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(tmp), "encrypted-archive")
	defer func() { finalErr = errors.Join(finalErr, file.Close()) }()
	if err = write(dir, file); err != nil {
		return err
	}
	if err = unix.Fstat(tmp, &st); err != nil || st.Nlink != 0 || st.Size <= 0 || st.Mode&0o7777 != 0o600 {
		return ErrUnsafePath
	}
	if err = requireMediaDirectoryBinding(parent, dir); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = linkAnonymousMediaFD(file, dir, name); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	var published unix.Stat_t
	if err = unix.Fstat(tmp, &published); err != nil || published.Nlink != 1 || published.Size != st.Size || published.Mode != st.Mode || published.Uid != uint32(os.Geteuid()) {
		return ErrUnsafePath
	}
	if err = requireRecoveryName(dir, name, &published); err != nil {
		return err
	}
	return requireMediaDirectoryBinding(parent, dir)
}

type archiveEntry struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type archiveManifest struct {
	Format     int            `json:"format"`
	AppVersion string         `json:"app_version"`
	BuildID    string         `json:"build_id"`
	Schema     int            `json:"schema_version"`
	CreatedAt  string         `json:"created_at"`
	Instance   string         `json:"server_instance_id"`
	Epoch      string         `json:"dataset_epoch"`
	Files      []archiveEntry `json:"files"`
}

// StreamRecoverySet writes sensitive plaintext only to the caller's encryption
// pipe. The caller must discard the entire result on any error, even after EOF.
func StreamRecoverySet(ctx context.Context, snapshot, objects, version, build string, dst io.Writer) error {
	_, err := streamRecoverySetAt(ctx, snapshot, objects, version, build, stamp(time.Now().UTC()), dst, nil)
	return err
}

func streamRecoverySetAt(ctx context.Context, snapshot, objects, version, build, created string, dst io.Writer, inventory *RecoveryInventory) (SnapshotMediaReport, error) {
	return withSnapshotMedia(ctx, snapshot, objects, func(tx *sql.Tx, dir *os.File, path string, schema int) error {
		// Only the recovery drill checks inventory. Preserve the ability to
		// capture a checkpoint even when a projection needs investigation.
		if inventory != nil {
			checked, err := checkRecoveryInventory(ctx, tx)
			if err != nil {
				return err
			}
			*inventory = checked
		}
		state, err := loadMediaRecoverySyncState(ctx, tx)
		if err != nil {
			return err
		}
		manifest := archiveManifest{Format: 1, AppVersion: version, BuildID: build, Schema: schema,
			CreatedAt: created, Instance: state.Instance, Epoch: state.Epoch}
		out := tar.NewWriter(dst)
		file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		database, err := archiveFile(ctx, out, file, "db/homebox.sqlite", 0)
		if err != nil {
			return err
		}
		manifest.Files = append(manifest.Files, database)
		marker := []byte(database.SHA256 + "  homebox.sqlite\n")
		if err = archiveBytes(out, "db/homebox.sqlite.sha256", marker); err != nil {
			return err
		}
		// No directory walk: unrelated private objects, stage files, owner
		// markers and keys must never enter the archive. UNION deduplicates
		// shared bytes across both roles, independent of owner membership.
		rows, err := tx.QueryContext(ctx, `SELECT sha256,bytes FROM media UNION SELECT sha256,bytes FROM media_thumbnails ORDER BY sha256`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var digest string
			var size int64
			if err = rows.Scan(&digest, &size); err != nil {
				return err
			}
			if !validMediaDigest(digest) || size <= 0 || size > maxMediaFileBytes {
				return ErrDomainState
			}
			key := "sha256-" + digest
			fd, err := unix.Openat(int(dir.Fd()), key, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				return err
			}
			entry, err := archiveFile(ctx, out, os.NewFile(uintptr(fd), "archive-object"), "objects/"+key, size)
			if err != nil {
				return err
			}
			if entry.SHA256 != digest {
				return errMediaObjectInvalid
			}
			manifest.Files = append(manifest.Files, entry)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		encoded, err := json.Marshal(manifest)
		if err != nil {
			return err
		}
		if err = archiveBytes(out, "manifest.json", encoded); err != nil {
			return err
		}
		return out.Close()
	})
}

func archiveBytes(out *tar.Writer, name string, contents []byte) error {
	if err := out.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(contents))}); err != nil {
		return err
	}
	_, err := out.Write(contents)
	return err
}

// archiveFile owns the descriptor. Hash the bytes actually given to tar, not
// just an earlier read of the same path. Only the database has no expected size.
func archiveFile(ctx context.Context, out *tar.Writer, file *os.File, name string, size int64) (_ archiveEntry, finalErr error) {
	defer func() { finalErr = errors.Join(finalErr, file.Close()) }()
	var before, after unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &before); err != nil {
		return archiveEntry{}, err
	}
	if before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 || before.Mode&0o7077 != 0 || before.Size <= 0 || size != 0 && before.Size != size {
		return archiveEntry{}, ErrUnsafePath
	}
	if err := out.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: before.Size}); err != nil {
		return archiveEntry{}, err
	}
	hash := sha256.New()
	if err := copyArchiveBytes(ctx, io.MultiWriter(out, hash), file, before.Size); err != nil {
		return archiveEntry{}, err
	}
	if err := unix.Fstat(int(file.Fd()), &after); err != nil || before.Ctim != after.Ctim || before.Size != after.Size {
		return archiveEntry{}, ErrUnsafePath
	}
	return archiveEntry{Path: name, Bytes: before.Size, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}
