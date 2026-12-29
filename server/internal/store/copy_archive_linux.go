//go:build linux

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// CopyRecoveryArchive relies on the separately trusted digest from db archive.
// It neither opens a key nor authenticates the contents of the encrypted set.
func CopyRecoveryArchive(ctx context.Context, path, digest, destination string) (finalErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validMediaDigest(digest) || !strings.HasSuffix(path, ".tar.gpg") || !filepath.IsAbs(path) || !filepath.IsAbs(destination) {
		return ErrUnsafePath
	}
	if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
		return ErrUnsafePath
	}
	input, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, input.Close()) }()
	before, err := archiveInputStat(input)
	if err != nil {
		return err
	}
	unchanged := func() error {
		var named unix.Stat_t
		if unix.Lstat(path, &named) != nil || !sameMediaFile(before, named) || named.Ctim != before.Ctim || named.Size != before.Size {
			return ErrUnsafePath
		}
		return nil
	}
	// Reject a mistaken source before writing any of its bytes to the target.
	if err = checkArchiveBytes(ctx, input, before.Size, digest); err != nil {
		return err
	}
	return publishArchive(ctx, destination, "recovery.tar.gpg", func(dir, output *os.File) error {
		if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return err
		}
		if _, err := dir.Readdirnames(1); !errors.Is(err, io.EOF) {
			return ErrUnsafePath
		}
		if err := requireSpace(destination, uint64(before.Size), defaultReserveBytes); err != nil {
			return err
		}
		if err := unchanged(); err != nil {
			return err
		}
		if err := copyArchiveBytes(ctx, output, io.NewSectionReader(input, 0, before.Size), before.Size); err != nil {
			return err
		}
		if err := output.Sync(); err != nil {
			return err
		}
		if err := checkArchiveBytes(ctx, output, before.Size, digest); err != nil {
			return err
		}
		return unchanged()
	})
}

func checkArchiveBytes(ctx context.Context, file *os.File, size int64, digest string) error {
	hash := sha256.New()
	if err := copyArchiveBytes(ctx, hash, io.NewSectionReader(file, 0, size), size); err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil || info.Size() != size || hex.EncodeToString(hash.Sum(nil)) != digest {
		return errInvalidArchive
	}
	return nil
}
