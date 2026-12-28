//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"homebox/internal/store"
)

func verifyArchiveCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("homebox db verify-archive", flag.ContinueOnError)
	flags.SetOutput(stderr)
	archive := flags.String("archive", "", "Private encrypted recovery set")
	digest := flags.String("sha256", "", "Trusted archive_sha256 saved separately at creation")
	keyFile := flags.String("key-file", "", "Separate private archive key file")
	scratch := flags.String("scratch", "", "Empty private .gallerygo in a disposable local source")
	rehearse := flags.Bool("rehearse-access", false, "Rehearse session revocation and epoch rotation in memory (database up to 64 MiB)")
	confirm := flags.String("confirm", "", "Type VERIFY_PRIVATE_DATA to stage private data temporarily")
	timeout := flags.Duration("timeout", 10*time.Minute, "Maximum operation duration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *archive == "" || !store.ValidMediaDigest(*digest) || *scratch == "" || *keyFile == "" || *confirm != "VERIFY_PRIVATE_DATA" || *timeout <= 0 {
		return errors.New("provide --archive, --sha256, --key-file, --scratch, --confirm VERIFY_PRIVATE_DATA and a positive timeout")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	path, err := filepath.Abs(*archive)
	if err != nil {
		return store.ErrUnsafePath
	}
	key, err := readArchiveKey(*keyFile, filepath.Dir(path), *scratch)
	if err != nil {
		return errors.New("invalid or unsafe archive key file")
	}
	defer clear(key)
	report, err := store.VerifyRecoveryArchive(ctx, path, *digest, *scratch, *rehearse, func(input, output *os.File, limit int64) error {
		cmd, closeKey, err := archiveGPG(ctx, key, true)
		if err != nil {
			return err
		}
		defer closeKey()
		cmd.Args = append(cmd.Args, "--max-output", strconv.FormatInt(limit, 10), "--no-auto-key-retrieve")
		cmd.Stdin, cmd.Stdout = input, output
		return cmd.Run()
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("archive verification failed; check the trusted digest, key, GnuPG, format, inventory consistency, optional access rehearsal (64 MiB database limit), private directories and free space; inspect scratch for sensitive leftovers")
	}
	return json.NewEncoder(stdout).Encode(struct {
		Verified        bool `json:"archive_verified"`
		AccessRehearsed bool `json:"access_reset_rehearsed,omitempty"`
		store.RecoveryArchiveReport
	}{true, *rehearse, report})
}
