package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"
	_ "time/tzdata" // Keep IANA civil-date rules available without host zone files.

	"homebox/internal/store"
)

var (
	version = "0.1.0-dev"
	buildID = "local"
)

const usage = `HomeBox

Usage:
  homebox version
  homebox serve [--listen HOST:PORT] [--database PATH] [--web-dir DIR]
                [--public-origin ORIGIN] [--tls-cert FILE --tls-key FILE]
                [--trusted-proxy IP_PREFIX ...] [--require-non-root]
  homebox db migrate [--database PATH] [--allow-legacy] [--legacy-units FILE]
                     [--backup-dir DIR] [--reserve-bytes BYTES] [--timeout DURATION]
  homebox db check [--database PATH] [--timeout DURATION]
  homebox db snapshot --database PATH --confirm DATABASE_ONLY [--reserve-bytes BYTES] [--timeout DURATION]
  homebox db verify-snapshot --snapshot PATH [--timeout DURATION]
  homebox db verify-media --snapshot PATH --objects DIR [--timeout DURATION]
  homebox db archive --snapshot PATH --objects DIR --key-file PRIVATE_FILE
                     --confirm ENCRYPT_PRIVATE_DATA [--timeout DURATION]
  homebox db copy-archive --archive PATH --sha256 TRUSTED_DIGEST --destination EMPTY_PRIVATE_DIR
                          --confirm COPY_CIPHERTEXT [--timeout DURATION]
  homebox db verify-archive --archive PATH --sha256 TRUSTED_DIGEST --key-file PRIVATE_FILE
                            --scratch EMPTY_PRIVATE_DIR --confirm VERIFY_PRIVATE_DATA [--rehearse-access] [--timeout DURATION]
  homebox db stage-archive --archive PATH --sha256 TRUSTED_DIGEST --key-file PRIVATE_FILE
                           --scratch EMPTY_PRIVATE_DIR --confirm STAGE_UNENCRYPTED_COPY [--timeout DURATION]
  homebox db prepare-drill --archive PATH --sha256 TRUSTED_DIGEST --key-file PRIVATE_FILE
                           --scratch EMPTY_PRIVATE_DIR --confirm PREPARE_WRITABLE_DRILL [--docker] [--timeout DURATION]
  homebox auth bootstrap --output PRIVATE_FILE [--database PATH] [--timeout DURATION]
  homebox auth reset-password --output PRIVATE_FILE --confirm RESET_PASSWORD
                              [--database PATH] [--timeout DURATION]

Database commands require exclusive access to a local, private data directory.
Snapshots are unencrypted, may contain password hashes and exclude media files.
Serve requires a real frontend build and an already migrated database.
Authentication, locations, taxonomy, and catalog APIs are implemented; remaining domains are in development.
HTTP is restricted to direct loopback development; LAN/VPN requires trusted HTTPS.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "homebox:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) (finalErr error) {
	if len(args) == 0 || (len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h")) {
		_, err := io.WriteString(stdout, usage)
		return err
	}
	if args[0] == "version" && len(args) == 1 {
		return json.NewEncoder(stdout).Encode(struct {
			Version string `json:"version"`
			BuildID string `json:"build_id"`
			OS      string `json:"os"`
			Arch    string `json:"arch"`
		}{version, buildID, runtime.GOOS, runtime.GOARCH})
	}
	if args[0] == "serve" {
		return serve(ctx, args[1:], stdout, stderr)
	}
	if args[0] == "auth" {
		return authCommand(ctx, args[1:], stdout, stderr)
	}
	if len(args) < 2 || args[0] != "db" {
		return errors.New("unknown command; run 'homebox --help'")
	}
	verb := args[1]
	if verb == "verify-archive" || verb == "stage-archive" || verb == "prepare-drill" {
		return verifyArchiveCommand(ctx, verb, args[2:], stdout, stderr)
	}
	if verb == "copy-archive" {
		return copyArchiveCommand(ctx, args[2:], stdout, stderr)
	}
	if verb == "archive" {
		return archiveCommand(ctx, args[2:], stdout, stderr)
	}
	if verb != "migrate" && verb != "check" && verb != "snapshot" && verb != "verify-snapshot" && verb != "verify-media" {
		return errors.New("unknown database command; run 'homebox --help'")
	}
	flags := flag.NewFlagSet("homebox db "+verb, flag.ContinueOnError)
	flags.SetOutput(stderr)
	timeout := flags.Duration("timeout", 2*time.Minute, "Maximum operation duration")
	var database, snapshot, objects, backupDir, mappingsPath, confirm string
	var allowLegacy bool
	var reserve uint64
	if verb == "verify-snapshot" || verb == "verify-media" {
		flags.StringVar(&snapshot, "snapshot", "", "Private SQLite snapshot with an adjacent .sha256 marker")
		if verb == "verify-media" {
			flags.StringVar(&objects, "objects", "", "Existing private directory of content-addressed media objects")
		}
	} else if verb == "snapshot" {
		flags.StringVar(&database, "database", "", "Existing local SQLite database file (required)")
		flags.StringVar(&confirm, "confirm", "", "Type DATABASE_ONLY to create an unencrypted private snapshot without media files")
	} else {
		flags.StringVar(&database, "database", "data/homebox.sqlite", "Local SQLite database file")
	}
	if verb == "migrate" {
		flags.BoolVar(&allowLegacy, "allow-legacy", false, "Adopt an exact reference v0.7/v0.9 database after a verified snapshot")
		flags.StringVar(&mappingsPath, "legacy-units", "", "JSON map of legacy item IDs to base_unit and scale_factor")
		flags.StringVar(&backupDir, "backup-dir", "", "Private pre-migration snapshot directory; default is beside the database")
	}
	if verb == "migrate" || verb == "snapshot" {
		flags.Uint64Var(&reserve, "reserve-bytes", 16<<20, "Free-space reserve in addition to twice the logical database size")
	}
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments after database command")
	}
	if *timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if verb == "verify-media" {
		if snapshot == "" || objects == "" {
			return errors.New("--snapshot PATH and --objects DIR are required")
		}
		report, err := store.VerifySnapshotMedia(ctx, snapshot, objects)
		if err != nil {
			// Do not print filesystem paths, object keys or database values.
			for _, safe := range []error{context.Canceled, context.DeadlineExceeded, store.ErrSnapshotMediaPending, store.ErrSnapshotMediaClaim, store.ErrMigrationRequired, store.ErrNewerSchema, store.ErrSchemaChanged} {
				if errors.Is(err, safe) {
					return safe
				}
			}
			return errors.New("snapshot media verification failed; check the snapshot, private directory and referenced objects")
		}
		return json.NewEncoder(stdout).Encode(report)
	}
	if verb == "verify-snapshot" {
		if snapshot == "" {
			return errors.New("--snapshot is required")
		}
		if err := store.VerifySnapshot(ctx, snapshot); err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(struct {
			Verified bool `json:"verified"`
		}{true})
	}
	if verb == "snapshot" {
		if database == "" || confirm != "DATABASE_ONLY" {
			return errors.New("--database PATH and --confirm DATABASE_ONLY are required for an unencrypted snapshot without media files")
		}
		result, err := store.CreateDatabaseSnapshot(ctx, database, reserve)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(struct {
			store.DatabaseSnapshot
			Scope              string `json:"scope"`
			Encrypted          bool   `json:"encrypted"`
			MediaFilesIncluded bool   `json:"media_files_included"`
		}{DatabaseSnapshot: result, Scope: "database_only", Encrypted: false, MediaFilesIncluded: false})
	}
	var mappings map[string]store.UnitMapping
	if mappingsPath != "" {
		var err error
		mappings, err = readUnitMappings(mappingsPath)
		if err != nil {
			return err
		}
	}
	db, err := store.Open(ctx, store.Config{Path: database, Migrate: verb == "migrate", AllowLegacy: allowLegacy,
		BackupDir: backupDir, ReserveBytes: reserve, LegacyUnits: mappings})
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, db.Close()) }()
	health, err := db.Check(ctx)
	if err != nil {
		return err
	}
	if verb == "check" {
		return json.NewEncoder(stdout).Encode(health)
	}
	return json.NewEncoder(stdout).Encode(struct {
		Migration store.MigrationReport `json:"migration"`
		Database  store.Health          `json:"database"`
	}{db.Report(), health})
}

func readUnitMappings(path string) (map[string]store.UnitMapping, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("unit mappings must be a regular JSON file no larger than 1 MiB")
	}
	decoder := json.NewDecoder(io.LimitReader(file, (1<<20)+1))
	decoder.DisallowUnknownFields()
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("unit mappings must be a JSON object")
	}
	mappings := make(map[string]store.UnitMapping)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		id, ok := key.(string)
		if !ok {
			return nil, errors.New("unit mapping keys must be item IDs")
		}
		if _, exists := mappings[id]; exists {
			return nil, errors.New("duplicate item ID in unit mappings")
		}
		var mapping store.UnitMapping
		if err = decoder.Decode(&mapping); err != nil {
			return nil, fmt.Errorf("decode unit mapping: %w", err)
		}
		mappings[id] = mapping
	}
	if _, err = decoder.Token(); err != nil {
		return nil, err
	}
	var extra any
	if err = decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("unit mappings must contain exactly one JSON object")
	}
	return mappings, nil
}
