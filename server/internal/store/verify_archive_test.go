package store

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func archiveScratch(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(privateTempDir(t), ".homebox-recovery")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func requireEmptyScratch(t *testing.T, dir string) {
	t.Helper()
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("scratch not empty", err)
	}
}

func TestVerifyArchiveRequiresPinnedInputAndPrivateScratch(t *testing.T) {
	path := filepath.Join(privateTempDir(t), "fixture.tar.gpg")
	data := []byte("provisional")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	calls := 0
	failure := errors.New("decrypt failed after writing")
	decrypt := func(input, output *os.File, limit int64) error {
		calls++
		if n, err := io.Copy(output, input); err != nil || n != limit {
			t.Fatal("wrong decrypt input or limit", err)
		}
		return failure
	}
	scratch := archiveScratch(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := VerifyRecoveryArchive(ctx, path, digest, scratch, true, decrypt); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := os.Symlink(path, path+".alias"); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(privateTempDir(t), ".homebox-recovery")
	if err := os.Symlink(scratch, alias); err != nil {
		t.Fatal(err)
	}
	occupied := archiveScratch(t)
	other := filepath.Join(occupied, "homebox.sqlite")
	if err := os.WriteFile(other, data, 0o600); err != nil {
		t.Fatal(err)
	}
	public := archiveScratch(t)
	if err := os.Chmod(public, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, test := range [][3]string{
		{path, strings.Repeat("0", 64), scratch}, {path + ".alias", digest, scratch},
		{path, digest, privateTempDir(t)}, {path, digest, alias}, {path, digest, public}, {path, digest, occupied},
	} {
		if _, err := VerifyRecoveryArchive(t.Context(), test[0], test[1], test[2], true, decrypt); err == nil || calls != 0 {
			t.Fatal("unsafe input reached decrypt")
		}
	}
	if got, err := os.ReadFile(other); err != nil || !bytes.Equal(got, data) {
		t.Fatal("unrelated file modified")
	}
	if report, err := VerifyRecoveryArchive(t.Context(), path, digest, scratch, true, decrypt); !errors.Is(err, failure) || calls != 1 || report != (RecoveryArchiveReport{}) {
		t.Fatal("used provisional plaintext", err)
	}
	requireEmptyScratch(t, scratch)
}

type archiveReadHook func([]byte) (int, error)

func (read archiveReadHook) Read(b []byte) (int, error) { return read(b) }

func TestVerifyArchivePreservesReplacement(t *testing.T) {
	scratch := archiveScratch(t)
	dir, err := openPrivateMediaDirectory(scratch)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var buf bytes.Buffer
	out := tar.NewWriter(&buf)
	if err := archiveBytes(out, "db/homebox.sqlite", []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := out.Flush(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(scratch, "homebox.sqlite")
	// Swap the completed first member before the next header is read.
	src := io.MultiReader(&buf, archiveReadHook(func([]byte) (int, error) {
		if err := os.Rename(path, path+".held"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("unrelated"), 0o600); err != nil {
			t.Fatal(err)
		}
		return 0, io.EOF
	}))
	if _, err := verifyArchiveStream(t.Context(), scratch, dir, src, int64(buf.Len())); !errors.Is(err, ErrUnsafePath) {
		t.Fatal("replacement not detected", err)
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "unrelated" {
		t.Fatal("replacement lost", err)
	}
}

func TestVerifyArchiveCanonicalMembersAndClaims(t *testing.T) {
	snapshot, objects, _ := snapshotMediaFixture(t)
	var stream bytes.Buffer
	if err := StreamRecoverySet(t.Context(), snapshot.Path, objects, "fixture", "build", &stream); err != nil {
		t.Fatal(err)
	}
	scratch := archiveScratch(t)
	dir, err := openPrivateMediaDirectory(scratch)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	check := func(t *testing.T, data []byte, valid bool) {
		t.Helper()
		got, err := verifyArchiveStream(t.Context(), scratch, dir, bytes.NewReader(data), int64(len(data)))
		want := RecoveryArchiveReport{
			SnapshotMediaReport: SnapshotMediaReport{Originals: 2, Thumbnails: 2, Links: 3},
			Inventory:           RecoveryInventory{Locations: 3, Items: 2, Units: 1, NonzeroStock: 1, ZeroStock: 1},
		}
		if valid && (err != nil || got != want) {
			t.Fatal("valid stream refused", got, err)
		}
		if !valid && (err == nil || got != (RecoveryArchiveReport{})) {
			t.Fatal("accepted invalid stream or returned partial counts", got, err)
		}
		requireEmptyScratch(t, scratch)
	}
	original := stream.Bytes()
	check(t, original, true)
	check(t, original[:len(original)-512], false)
	check(t, append(bytes.Clone(original), 'x'), false)
	for _, kind := range []string{"traversal", "symlink", "hardlink", "duplicate", "missing", "extra", "oversize", "object", "database", "manifest", "epoch"} {
		t.Run(kind, func(t *testing.T) {
			var rebuilt bytes.Buffer
			out := tar.NewWriter(&rebuilt)
			in := tar.NewReader(bytes.NewReader(original))
			for i := 0; ; i++ {
				h, err := in.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(in)
				if err != nil {
					t.Fatal(err)
				}
				if i == 0 && kind == "database" {
					body[0] ^= 1
				}
				if i == 2 {
					switch kind {
					case "traversal":
						h.Name = "objects/../../outside"
					case "symlink", "hardlink":
						h.Typeflag = tar.TypeSymlink
						if kind == "hardlink" {
							h.Typeflag = tar.TypeLink
						}
						h.Size, h.Linkname, body = 0, "../outside", nil
					case "duplicate":
						if err := archiveBytes(out, h.Name, body); err != nil {
							t.Fatal(err)
						}
					case "missing":
						continue
					case "extra":
						if err := archiveBytes(out, "objects/sha256-"+strings.Repeat("0", 64), body); err != nil {
							t.Fatal(err)
						}
					case "oversize":
						h.Size = maxMediaFileBytes + 1
					case "object":
						body[0] ^= 1
					}
				}
				if h.Name == "manifest.json" && (kind == "manifest" || kind == "epoch") {
					var m archiveManifest
					if err := json.Unmarshal(body, &m); err != nil {
						t.Fatal(err)
					}
					if kind == "epoch" {
						m.Epoch += "x"
					} else {
						m.Files[0].Bytes++
					}
					body, err = json.Marshal(m)
					if err != nil {
						t.Fatal(err)
					}
					h.Size = int64(len(body))
				}
				if err := out.WriteHeader(h); err != nil {
					t.Fatal(err)
				}
				if kind == "oversize" && i == 2 {
					check(t, rebuilt.Bytes(), false)
					return
				}
				if _, err := out.Write(body); err != nil {
					t.Fatal(err)
				}
			}
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
			check(t, rebuilt.Bytes(), false)
		})
	}
}

// Opt in to building the real CLI so the store's private synthetic fixture can
// cross the process boundary without a production-only fixture or test API.
func TestVerifyArchiveMediaCLI(t *testing.T) {
	if os.Getenv("HOMEBOX_TEST_ARCHIVE_CLI") != "1" {
		t.Skip("set HOMEBOX_TEST_ARCHIVE_CLI=1 to build and run the host CLI with GnuPG")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	binary := filepath.Join(privateTempDir(t), "homebox")
	build := exec.CommandContext(ctx, "go", "build", "-p", "1", "-mod=readonly", "-o", binary, "../../cmd/homebox")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOPROXY=off", "GOTOOLCHAIN=local")
	if err := build.Run(); err != nil {
		t.Fatal("CLI build failed", err)
	}
	key := filepath.Join(privateTempDir(t), "test.key")
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte(hex.EncodeToString(secret[:])), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GNUPGHOME", privateTempDir(t))
	run := func(t *testing.T, args ...string) map[string]any {
		t.Helper()
		data, err := exec.CommandContext(ctx, binary, args...).Output()
		var result map[string]any
		if err != nil || json.Unmarshal(data, &result) != nil {
			t.Fatal("recovery CLI failed", err)
		}
		return result
	}
	destination := privateTempDir(t)
	copyPath := filepath.Join(destination, "recovery.tar.gpg")
	var sourceObjects, sourceSnapshot, databaseDigest, archiveDigest string
	// Let the subtest's temporary directories expire before recovery. Only
	// the encrypted copy, key and trusted digests survive outside the source.
	if !t.Run("package", func(t *testing.T) {
		snapshot, objects, _ := snapshotMediaFixture(t)
		sourceObjects, sourceSnapshot, databaseDigest = objects, snapshot.Path, snapshot.SHA256
		archive := run(t, "db", "archive", "--snapshot", snapshot.Path, "--objects", objects, "--key-file", key, "--confirm", "ENCRYPT_PRIVATE_DATA")
		archiveDigest = archive["archive_sha256"].(string)
		copied := run(t, "db", "copy-archive", "--archive", archive["archive_path"].(string), "--sha256", archiveDigest,
			"--destination", destination, "--confirm", "COPY_CIPHERTEXT")
		if len(copied) != 2 || copied["copy_verified"] != true || copied["archive_sha256"] != archiveDigest {
			t.Fatal("unexpected handoff report")
		}
		if err := VerifySnapshot(ctx, snapshot.Path); err != nil {
			t.Fatal(err)
		}
	}) {
		t.FailNow()
	}
	for _, path := range []string{sourceObjects, sourceSnapshot} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("source still available during recovery", err)
		}
	}
	scratch := archiveScratch(t)
	args := []string{"db", "verify-archive", "--archive", copyPath, "--sha256", archiveDigest, "--key-file", key, "--scratch", scratch, "--confirm", "VERIFY_PRIVATE_DATA", "--rehearse-access"}
	result := run(t, args...)
	if result["archive_verified"] != true || result["access_reset_rehearsed"] != true || len(result) != 6 || result["original_references"] != float64(2) || result["thumbnail_references"] != float64(2) || result["owner_links"] != float64(3) {
		t.Fatal("unexpected recovery report")
	}
	requireEmptyScratch(t, scratch)
	counts := result["inventory"].(map[string]any)
	if len(counts) != 11 || counts["live_locations"] != float64(3) || counts["items"] != float64(2) || counts["units"] != float64(1) || counts["nonzero_stock_rows"] != float64(1) || counts["zero_stock_rows"] != float64(1) {
		t.Fatal("unexpected initial inventory report")
	}
	workspace := archiveScratch(t)
	stage := []string{"db", "stage-archive", "--archive", copyPath, "--sha256", archiveDigest, "--key-file", key, "--scratch", workspace, "--confirm", "STAGE_UNENCRYPTED_COPY"}
	staged := run(t, stage...)
	if staged["archive_verified"] != true || staged["unencrypted_copy_staged"] != true || len(staged) != 6 || staged["owner_links"] != float64(3) {
		t.Fatal("unexpected stage report")
	}
	base := filepath.Join(workspace, "recovered")
	checkpoint := filepath.Join(base, "homebox.sqlite")
	if out, err := exec.CommandContext(ctx, binary, stage...).Output(); err == nil || len(out) != 0 {
		t.Fatal("staged twice into an occupied directory")
	}
	media := run(t, "db", "verify-media", "--snapshot", checkpoint, "--objects", filepath.Join(base, "objects"))
	if media["original_references"] != float64(2) || media["thumbnail_references"] != float64(2) || media["owner_links"] != float64(3) {
		t.Fatal("unexpected staged objects")
	}
	checkStagedAccess(t, checkpoint)
	if _, err := os.Lstat(filepath.Join(base, "drill")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ordinary staging created a writable drill", err)
	}
	prepare := append([]string(nil), stage...)
	prepare[1], prepare[9], prepare[11] = "prepare-drill", archiveScratch(t), "PREPARE_WRITABLE_DRILL"
	prepared := run(t, prepare...)
	if prepared["archive_verified"] != true || prepared["unencrypted_copy_staged"] != true || prepared["writable_drill_prepared"] != true || len(prepared) != 7 {
		t.Fatal("unexpected writable drill report")
	}
	recovered := filepath.Join(prepare[9], "recovered")
	drillPath := filepath.Join(recovered, "drill", drillDatabase)
	check := run(t, "db", "check", "--database", drillPath)
	if check["integrity"] != "ok" || check["journal_mode"] != "wal" || check["foreign_keys"] != true {
		t.Fatal("drill did not pass the normal runtime checks")
	}
	exercisePreparedDrill(t, ctx, recovered)
	prepare[9] = archiveScratch(t)
	docker := append(prepare, "--docker")
	if result := run(t, docker...); result["docker_media_binding"] != true || result["writable_drill_prepared"] != true {
		t.Fatal("missing Docker drill report")
	}
	if out, err := exec.CommandContext(ctx, binary, prepare...).Output(); err == nil || len(out) != 0 {
		t.Fatal("rebound an occupied Docker drill to the host")
	}
	checkDockerDrillBinding(t, ctx, filepath.Join(prepare[9], "recovered", "drill", drillDatabase))
	// Exercise a separate, disposable database recovered from the verified
	// encrypted copy, then verify a new archive after movement and restart.
	moved, objects := exerciseRecoveredInventory(t, ctx, copyPath, databaseDigest, []byte(hex.EncodeToString(secret[:])))
	pack := []string{"db", "archive", "--snapshot", moved.Path, "--objects", objects, "--key-file", key, "--confirm", "ENCRYPT_PRIVATE_DATA"}
	incomplete := append([]string(nil), pack...)
	incomplete[5] = archiveScratch(t)
	if out, err := exec.CommandContext(ctx, binary, incomplete...).Output(); err == nil || len(out) != 0 {
		t.Fatal("published an archive without the recovered objects")
	}
	if _, err := os.Lstat(moved.Path + ".tar.gpg"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("incomplete recovery left an archive", err)
	}
	updated := run(t, pack...)
	after := append([]string(nil), args...)
	after[3], after[5] = updated["archive_path"].(string), updated["archive_sha256"].(string)
	checked := run(t, after...)
	counts = checked["inventory"].(map[string]any)
	if counts["nonzero_stock_rows"] != float64(2) || counts["zero_stock_rows"] != float64(0) || counts["inventory_events"] != float64(2) || checked["owner_links"] != float64(3) || checked["original_references"] != float64(2) || checked["thumbnail_references"] != float64(2) {
		t.Fatal("recovered movement or media did not survive restart")
	}
	requireEmptyScratch(t, scratch)
	ciphertext, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext[len(ciphertext)/2] ^= 1
	args[3] = filepath.Join(privateTempDir(t), "damaged.tar.gpg")
	if err := os.WriteFile(args[3], ciphertext, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, binary, args...).Output(); err == nil || len(out) != 0 {
		t.Fatal("reported success for a damaged copy")
	}
	requireEmptyScratch(t, scratch)
	stage[3], stage[9] = args[3], scratch
	if out, err := exec.CommandContext(ctx, binary, stage...).Output(); err == nil || len(out) != 0 {
		t.Fatal("staged damaged ciphertext")
	}
	requireEmptyScratch(t, scratch)
	prepare[3], prepare[9] = args[3], scratch
	if out, err := exec.CommandContext(ctx, binary, prepare...).Output(); err == nil || len(out) != 0 {
		t.Fatal("prepared a drill from damaged ciphertext")
	}
	requireEmptyScratch(t, scratch)
	if err := VerifySnapshot(ctx, moved.Path); err != nil {
		t.Fatal(err)
	}
}
