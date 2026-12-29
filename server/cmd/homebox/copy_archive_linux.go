//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"time"

	"homebox/internal/store"
)

func copyArchiveCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("homebox db copy-archive", flag.ContinueOnError)
	flags.SetOutput(stderr)
	archive := flags.String("archive", "", "Absolute path to the encrypted .tar.gpg file")
	digest := flags.String("sha256", "", "Separately trusted archive_sha256 from db archive")
	destination := flags.String("destination", "", "Absolute path to an empty private directory for recovery.tar.gpg")
	confirm := flags.String("confirm", "", "Type COPY_CIPHERTEXT to publish a checked copy without a key")
	timeout := flags.Duration("timeout", 10*time.Minute, "Maximum operation duration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *archive == "" || *destination == "" || !store.ValidMediaDigest(*digest) || *confirm != "COPY_CIPHERTEXT" || *timeout <= 0 {
		return errors.New("provide --archive, --sha256, --destination, --confirm COPY_CIPHERTEXT and a positive timeout")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if err := store.CopyRecoveryArchive(ctx, *archive, *digest, *destination); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("archive copy failed; check the trusted digest, private paths, empty destination, filesystem support and free space; do not rely on any output")
	}
	return json.NewEncoder(stdout).Encode(struct {
		Verified bool   `json:"copy_verified"`
		SHA256   string `json:"archive_sha256"`
	}{true, *digest})
}
