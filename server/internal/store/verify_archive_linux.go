//go:build linux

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
	"time"

	"golang.org/x/sys/unix"
)

// RecoveryWorkspaceName is reserved for offline recovery, not normal media storage.
const RecoveryWorkspaceName = ".homebox-recovery"

const (
	maxArchiveBytes    = 64 << 30
	maxArchiveObjects  = 65536
	maxArchiveManifest = 16 << 20
)

var errInvalidArchive = errors.New("invalid recovery archive")

// VerifyRecoveryArchive requires the ciphertext digest from the trusted sender,
// not a checksum supplied by the storage provider. Only decrypt the exact copy
// we hashed, and never interpret provisional output before decrypt succeeds.
func VerifyRecoveryArchive(ctx context.Context, path, digest, scratch string, rehearseAccess bool, decrypt ArchiveDecrypt) (RecoveryArchiveReport, error) {
	mode := verifyOnly
	if rehearseAccess {
		mode = rehearseOnly
	}
	return processRecoveryArchive(ctx, path, digest, scratch, decrypt, mode)
}

type ArchiveDecrypt func(input, output *os.File, limit int64) error

type archiveMode int

const (
	verifyOnly archiveMode = iota
	rehearseOnly
	stageCheckpoint
	prepareDrill
	prepareDockerDrill
)

func (mode archiveMode) writableDrill() bool {
	return mode == prepareDrill || mode == prepareDockerDrill
}

func processRecoveryArchive(ctx context.Context, path, digest, scratch string, decrypt ArchiveDecrypt, mode archiveMode) (report RecoveryArchiveReport, finalErr error) {
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if !validMediaDigest(digest) || filepath.Base(scratch) != RecoveryWorkspaceName {
		return report, ErrUnsafePath
	}
	scratch, err := filepath.Abs(scratch)
	if err != nil {
		return report, err
	}
	for _, name := range []string{scratch, path} {
		if resolved, err := filepath.EvalSymlinks(name); err != nil || resolved != name {
			return report, ErrUnsafePath
		}
	}
	input, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return report, err
	}
	defer func() {
		finalErr = errors.Join(finalErr, input.Close())
		if finalErr != nil {
			report = RecoveryArchiveReport{}
		}
	}()
	st, err := archiveInputStat(input)
	if err != nil {
		return report, err
	}
	size := st.Size
	dir, err := openPrivateMediaDirectory(scratch)
	if err != nil {
		return report, err
	}
	defer func() { finalErr = errors.Join(finalErr, dir.Close()) }()
	fd := int(dir.Fd())
	if err = unix.Fstat(fd, &st); err != nil || st.Mode&0o7777 != 0o700 || st.Uid != uint32(os.Geteuid()) {
		return report, ErrUnsafePath
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return report, err
	}
	if _, err = dir.Readdirnames(1); !errors.Is(err, io.EOF) {
		return report, ErrUnsafePath
	}
	// Keep extra headroom for the independent writable database and objects.
	factor := uint64(2)
	if mode.writableDrill() {
		factor++
	}
	if err = requireSpace(scratch, uint64(size)*factor, defaultReserveBytes); err != nil {
		return report, err
	}
	var copies [2]*os.File
	for i := range copies {
		tmp, err := unix.Openat(fd, ".", unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return report, err
		}
		copies[i] = os.NewFile(uintptr(tmp), "private-archive-check")
		defer func() { finalErr = errors.Join(finalErr, copies[i].Close()) }()
	}
	ciphertext, plain := copies[0], copies[1]
	hash := sha256.New()
	if err = copyArchiveBytes(ctx, io.MultiWriter(ciphertext, hash), input, size); err != nil {
		return report, err
	}
	if err = unix.Fstat(int(input.Fd()), &st); err != nil || st.Size != size || hex.EncodeToString(hash.Sum(nil)) != digest {
		return report, errInvalidArchive
	}
	if _, err = ciphertext.Seek(0, io.SeekStart); err != nil {
		return report, err
	}
	if err = decrypt(ciphertext, plain, size); err != nil {
		return report, err
	}
	info, err := plain.Stat()
	if err != nil || info.Size() <= 0 || info.Size() > size {
		return report, errInvalidArchive
	}
	report, err = verifyArchiveStream(ctx, scratch, dir, io.NewSectionReader(plain, 0, info.Size()), info.Size())
	if err != nil {
		return report, err
	}
	reader := tar.NewReader(io.NewSectionReader(plain, 0, info.Size()))
	if mode == stageCheckpoint || mode.writableDrill() {
		err = stageVerifiedCopy(ctx, scratch, dir, reader, report, mode)
	} else if mode == rehearseOnly {
		err = resetArchiveCopy(ctx, reader, report.Inventory, nil)
	}
	return report, err
}

func archiveInputStat(input *os.File) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(input.Fd()), &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) ||
		(st.Mode&0o7777 != 0o400 && st.Mode&0o7777 != 0o600) || st.Size <= 0 || st.Size > maxArchiveBytes {
		return unix.Stat_t{}, ErrUnsafePath
	}
	return st, nil
}

func copyArchiveBytes(ctx context.Context, dst io.Writer, src io.Reader, size int64) error {
	for size > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := io.CopyN(dst, src, min(size, 1<<20))
		if err != nil {
			return err
		}
		size -= n
	}
	return nil
}

// Keep a flat, exclusive working set. No archive path is used as a filesystem
// path. Never recursively remove a scratch directory or delete a replaced name.
func verifyArchiveStream(ctx context.Context, scratch string, dir *os.File, src io.Reader, remaining int64) (report RecoveryArchiveReport, finalErr error) {
	fd := int(dir.Fd())
	created := make(map[string]unix.Stat_t)
	defer func() {
		for name, original := range created {
			var current unix.Stat_t
			if err := unix.Fstatat(fd, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil || !sameMediaFile(original, current) || current.Nlink != 1 || current.Ctim != original.Ctim {
				finalErr = errors.Join(finalErr, ErrUnsafePath)
				continue
			}
			if err := unix.Unlinkat(fd, name, 0); err != nil {
				finalErr = errors.Join(finalErr, err)
			}
		}
		if finalErr != nil {
			report = RecoveryArchiveReport{}
		}
	}()
	actual := sha256.New()
	reader := tar.NewReader(io.TeeReader(src, actual))
	var meta struct {
		AppVersion string `json:"app_version"`
		BuildID    string `json:"build_id"`
		CreatedAt  string `json:"created_at"`
	}
	for index := 0; ; index++ {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		h, err := reader.Next()
		if err != nil || h.Typeflag != tar.TypeReg || h.Mode != 0o600 || h.Linkname != "" || h.Size <= 0 || h.Size > remaining {
			return report, errInvalidArchive
		}
		remaining -= h.Size
		if index >= 2 && h.Name == "manifest.json" {
			if h.Size > maxArchiveManifest {
				return report, errInvalidArchive
			}
			raw, err := io.ReadAll(reader)
			if err != nil || json.Unmarshal(raw, &meta) != nil || !authString(meta.AppVersion, 1, 256) || !authString(meta.BuildID, 1, 256) {
				return report, errInvalidArchive
			}
			if _, err = time.Parse(authTimestamp, meta.CreatedAt); err != nil {
				return report, errInvalidArchive
			}
			if _, err = reader.Next(); !errors.Is(err, io.EOF) {
				return report, errInvalidArchive
			}
			if n, err := io.CopyN(io.Discard, src, 1); n != 0 || !errors.Is(err, io.EOF) {
				return report, errInvalidArchive
			}
			break
		}
		var name string
		switch {
		case index == 0 && h.Name == "db/homebox.sqlite":
			name = "homebox.sqlite"
		case index == 1 && h.Name == "db/homebox.sqlite.sha256" && h.Size <= 512:
			name = "homebox.sqlite.sha256"
		case index >= 2 && index < maxArchiveObjects+2 && h.Size <= maxMediaFileBytes:
			digest, ok := strings.CutPrefix(h.Name, "objects/sha256-")
			if !ok || !validMediaDigest(digest) {
				return report, errInvalidArchive
			}
			name = "sha256-" + digest
		default:
			return report, errInvalidArchive
		}
		if _, duplicate := created[name]; duplicate {
			return report, errInvalidArchive
		}
		tmp, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return report, err
		}
		file := os.NewFile(uintptr(tmp), "private-recovery-member")
		err = copyArchiveBytes(ctx, file, reader, h.Size)
		var identity unix.Stat_t
		if statErr := unix.Fstat(tmp, &identity); statErr != nil {
			err = errors.Join(err, statErr)
		} else {
			created[name] = identity
		}
		if err = errors.Join(err, file.Close()); err != nil {
			return report, err
		}
	}
	if err := requireMediaDirectoryBinding(scratch, dir); err != nil {
		return report, err
	}
	// Rebuild format 1 from the verified SQLite ledger and referenced bytes.
	// Compare the entire encoding, including metadata, marker, exact membership,
	// order, header extensions, padding and terminator, not just declared hashes.
	expected := sha256.New()
	var err error
	report.SnapshotMediaReport, err = streamRecoverySetAt(ctx, filepath.Join(scratch, "homebox.sqlite"), scratch, meta.AppVersion, meta.BuildID, meta.CreatedAt, expected, &report.Inventory)
	if err != nil || !bytes.Equal(actual.Sum(nil), expected.Sum(nil)) {
		return report, errors.Join(errInvalidArchive, err)
	}
	return report, errors.Join(ctx.Err(), requireMediaDirectoryBinding(scratch, dir))
}
