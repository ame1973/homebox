//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"homebox/internal/store"
)

func archiveCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("homebox db archive", flag.ContinueOnError)
	flags.SetOutput(stderr)
	snapshot := flags.String("snapshot", "", "Verified private SQLite snapshot (output adds .tar.gpg)")
	objects := flags.String("objects", "", "Private directory of content-addressed objects")
	keyFile := flags.String("key-file", "", "Separate private file containing 32 random bytes encoded as 64 hex digits")
	confirm := flags.String("confirm", "", "Type ENCRYPT_PRIVATE_DATA to include credentials and private media")
	timeout := flags.Duration("timeout", 10*time.Minute, "Maximum operation duration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *snapshot == "" || *objects == "" || *keyFile == "" || *confirm != "ENCRYPT_PRIVATE_DATA" || *timeout <= 0 {
		return errors.New("provide --snapshot, --objects, --key-file, --confirm ENCRYPT_PRIVATE_DATA and a positive timeout")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	path, err := filepath.Abs(*snapshot)
	if err != nil {
		return store.ErrUnsafePath
	}
	key, err := readArchiveKey(*keyFile, filepath.Dir(path), *objects)
	if err != nil {
		return errors.New("invalid archive key file; use a separate private directory and a 64-digit random hex key")
	}
	defer clear(key)
	ciphertext := sha256.New()
	err = store.PublishRecoveryArchive(ctx, path, func(file *os.File) error {
		return encryptArchive(ctx, path, *objects, key, file, ciphertext)
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("archive failed; check snapshot media, private paths, available space, GnuPG and existing output; do not rely on partial files")
	}
	return json.NewEncoder(stdout).Encode(struct {
		Path      string `json:"archive_path"`
		SHA256    string `json:"archive_sha256"`
		RoundTrip bool   `json:"stream_round_trip"`
	}{path + ".tar.gpg", hex.EncodeToString(ciphertext.Sum(nil)), true})
}

func readArchiveKey(name, snapshotDir, objects string) ([]byte, error) {
	path, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	objects, err = filepath.Abs(objects)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent || pathWithin(snapshotDir, path) || pathWithin(objects, path) {
		return nil, store.ErrUnsafePath
	}
	info, err := os.Stat(parent)
	if err != nil || info.Mode().Perm() != 0o700 {
		return nil, store.ErrUnsafePath
	}
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var st unix.Stat_t
	if err = unix.Fstat(int(file.Fd()), &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) ||
		(st.Mode&0o7777 != 0o600 && st.Mode&0o7777 != 0o400) {
		return nil, store.ErrUnsafePath
	}
	data, err := io.ReadAll(io.LimitReader(file, 66))
	key := bytes.TrimSuffix(data, []byte{'\n'})
	var decoded [32]byte
	defer clear(decoded[:])
	if err != nil || len(key) != 64 {
		return nil, store.ErrUnsafePath
	}
	if _, err = hex.Decode(decoded[:], key); err != nil {
		return nil, err
	}
	return key, nil
}

// GnuPG receives the passphrase via a dedicated inherited pipe, never argv,
// environment, the archive stream or a shell. Use the same key for readback.
func archiveGPG(ctx context.Context, key []byte, decrypt bool) (*exec.Cmd, func() error, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	_, err = writer.Write(key)
	if err = errors.Join(err, writer.Close()); err != nil {
		return nil, nil, errors.Join(err, reader.Close())
	}
	args := []string{"--no-options", "--batch", "--no-tty", "--no-symkey-cache", "--pinentry-mode", "loopback", "--passphrase-fd", "3", "--output", "-"}
	if decrypt {
		args = append(args, "--decrypt")
	} else {
		args = append(args, "--cipher-algo", "AES256", "--compress-algo", "none", "--symmetric")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/gpg", args...)
	cmd.ExtraFiles = []*os.File{reader}
	return cmd, reader.Close, nil
}

func encryptArchive(ctx context.Context, snapshot, objects string, key []byte, file *os.File, ciphertext io.Writer) error {
	enc, closeKey, err := archiveGPG(ctx, key, false)
	if err != nil {
		return err
	}
	defer closeKey()
	enc.Stdout = file
	pipe, err := enc.StdinPipe()
	if err != nil {
		return err
	}
	if err = enc.Start(); err != nil {
		return errors.Join(err, pipe.Close())
	}
	plain := sha256.New()
	err = store.StreamRecoverySet(ctx, snapshot, objects, version, buildID, io.MultiWriter(pipe, plain))
	if err = errors.Join(err, pipe.Close(), enc.Wait()); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	dec, closeKey, err := archiveGPG(ctx, key, true)
	if err != nil {
		return err
	}
	defer closeKey()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	actual := sha256.New()
	input := &io.LimitedReader{R: file, N: info.Size()}
	dec.Stdin, dec.Stdout = io.TeeReader(input, ciphertext), actual
	if err = dec.Run(); err != nil || input.N != 0 || !bytes.Equal(actual.Sum(nil), plain.Sum(nil)) {
		return errors.New("encrypted stream readback failed")
	}
	return ctx.Err()
}
