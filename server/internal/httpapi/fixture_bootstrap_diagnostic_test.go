package httpapi

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homebox/internal/password"
	"homebox/internal/store"
)

func newTriggeredAuthFixture(t *testing.T, trigger string) (*store.Auth, *store.Store, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "fixture.sqlite")
	db, err := store.Open(t.Context(), store.Config{Path: path, Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := raw.ExecContext(t.Context(), trigger)
	if err = errors.Join(writeErr, raw.Close()); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), store.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	auth, err := db.NewAuth(store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return auth, db, path
}

func TestHTTPBootstrapFixtureDiagnosticIsMetadataOnly(t *testing.T) {
	auth, db, path := newTestAuthFixture(t)
	token, _, err := auth.IssueBootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	value := diagnoseFixtureBootstrap(t, db, path, token, time.Now().UTC().Add(time.Minute))
	for _, expected := range []string{"clock comparisons:", "end_before_start=true", "creation_before_expiry=true", "epoch_matches=true", "unconfigured=true"} {
		if !strings.Contains(value, expected) {
			t.Fatal("bootstrap diagnostic omitted a safe relationship", expected)
		}
	}
	digest := sha256.Sum256([]byte(token))
	for _, private := range []string{token, hex.EncodeToString(digest[:]), path, initialPassword} {
		if strings.Contains(value, private) {
			t.Fatal("bootstrap diagnostic exposed private fixture material")
		}
	}
	if result := diagnoseFixtureBootstrap(t, nil, "private-path", "private-token", time.Now().UTC()); result != "fixture inspection unavailable" {
		t.Fatal("a missing Store returned an unsafe diagnostic")
	}
}

func TestHTTPBootstrapFixtureDiagnosticFailsClosedWithoutMatchingToken(t *testing.T) {
	auth, db, path := newTestAuthFixture(t)
	if _, _, err := auth.IssueBootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	value := diagnoseFixtureBootstrap(t, db, path, "private-nonexistent-bootstrap", time.Now().UTC())
	if value != "fixture bootstrap inspection failed" || strings.Contains(value, path) || strings.Contains(value, "private-nonexistent-bootstrap") {
		t.Fatal("missing bootstrap was misdiagnosed or exposed private values")
	}
}

func TestHTTPBootstrapFixtureDiagnosticDoesNotRunOnSuccess(t *testing.T) {
	auth, _, _ := newTestAuthFixture(t)
	calls := 0
	setupAccount(t, auth, true, func(string, time.Time) string {
		calls++
		return "unexpected bootstrap diagnostic"
	}, func(string, time.Time) string {
		calls++
		return "unexpected session diagnostic"
	})
	if calls != 0 {
		t.Fatal("successful account provisioning ran a failure diagnostic")
	}
}

func TestHTTPBootstrapFixtureDiagnosesActualClockFailure(t *testing.T) {
	const childFlag = "HOMEBOX_FIXTURE_BOOTSTRAP_DIAGNOSTIC_CHILD"
	if os.Getenv(childFlag) == "1" {
		auth, db, path := newTriggeredAuthFixture(t, `CREATE TRIGGER future_bootstrap AFTER INSERT ON auth_bootstrap BEGIN
 UPDATE auth_bootstrap SET created_at='9999-12-31T23:59:59Z' WHERE singleton=1; END`)
		setupAccount(t, auth, true, func(token string, started time.Time) string {
			return diagnoseFixtureBootstrap(t, db, path, token, started)
		})
		t.Fatal("future bootstrap creation unexpectedly authenticated")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestHTTPBootstrapFixtureDiagnosesActualClockFailure$", "-test.v")
	command.Env = append(os.Environ(), childFlag+"=1")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("expected the deliberately failing child fixture")
	}
	text := string(output)
	for _, expected := range []string{"provision account: invalid or expired credentials", "start_before_creation=true", "end_before_creation=true", "creation_before_expiry=false", "epoch_matches=true", "unconfigured=true"} {
		if !strings.Contains(text, expected) {
			t.Fatal("child failure omitted a safe real-bootstrap diagnostic", expected)
		}
	}
	for _, private := range []string{initialPassword, changedPassword, "fixture.sqlite"} {
		if strings.Contains(text, private) {
			t.Fatal("child failure exposed a private fixture value")
		}
	}
}

func TestHTTPFixtureDiagnosesActualPasswordChangeClockFailure(t *testing.T) {
	const childFlag = "HOMEBOX_FIXTURE_PASSWORD_DIAGNOSTIC_CHILD"
	if os.Getenv(childFlag) == "1" {
		auth, db, path := newTriggeredAuthFixture(t, `CREATE TRIGGER future_password_session AFTER INSERT ON sessions BEGIN
 UPDATE sessions SET last_seen_at='9999-12-31T23:59:59Z' WHERE id=NEW.id; END`)
		setupAccount(t, auth, true, nil, func(token string, started time.Time) string {
			return diagnoseFixtureSession(t, &db, path, token, started)
		})
		t.Fatal("future session activity unexpectedly allowed password change")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestHTTPFixtureDiagnosesActualPasswordChangeClockFailure$", "-test.v")
	command.Env = append(os.Environ(), childFlag+"=1")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("expected the deliberately failing child fixture")
	}
	text := string(output)
	for _, expected := range []string{"fixture password change: invalid or expired credentials", "start_before_activity=true", "end_before_activity=true", "revoked=false", "epoch_matches=true"} {
		if !strings.Contains(text, expected) {
			t.Fatal("child failure omitted a safe real-session diagnostic", expected)
		}
	}
	for _, private := range []string{initialPassword, changedPassword, "fixture.sqlite"} {
		if strings.Contains(text, private) {
			t.Fatal("child failure exposed a private fixture value")
		}
	}
}
