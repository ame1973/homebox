package httpapi

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"homebox/internal/password"
	"homebox/internal/store"
)

// diagnoseFixtureBootstrap closes the disposable Store before a read-only
// inspection and returns boolean relationships, never the token or database path.
func diagnoseFixtureBootstrap(t *testing.T, db *store.Store, path, token string, started time.Time) string {
	t.Helper()
	ended := time.Now().UTC()
	if db == nil {
		return "fixture inspection unavailable"
	}
	if err := db.Close(); err != nil {
		return "fixture close failed"
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	inspection, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "fixture inspection failed"
	}
	defer inspection.Close()
	var created, expires string
	var epochMatches, unconfigured bool
	digest := sha256.Sum256([]byte(token))
	if err = inspection.QueryRowContext(t.Context(), `SELECT created_at,expires_at,
 dataset_epoch=(SELECT dataset_epoch FROM sync_state WHERE singleton=1),
 (SELECT COUNT(*) FROM admin_accounts)=0 FROM auth_bootstrap WHERE token_hash=?`, hex.EncodeToString(digest[:])).
		Scan(&created, &expires, &epochMatches, &unconfigured); err != nil {
		return "fixture bootstrap inspection failed"
	}
	creation, firstErr := time.Parse(time.RFC3339Nano, created)
	expiry, secondErr := time.Parse(time.RFC3339Nano, expires)
	if firstErr != nil || secondErr != nil {
		return "fixture bootstrap timestamps are invalid"
	}
	return fmt.Sprintf("clock comparisons: end_before_start=%t start_before_creation=%t end_before_creation=%t start_at_or_after_expiry=%t end_at_or_after_expiry=%t creation_before_expiry=%t epoch_matches=%t unconfigured=%t",
		ended.Before(started), started.Before(creation), ended.Before(creation), !started.Before(expiry), !ended.Before(expiry), creation.Before(expiry), epochMatches, unconfigured)
}

// diagnoseFixtureSession closes the disposable Store before opening its own
// database read-only. It returns relationships only, never paths or credentials.
func diagnoseFixtureSession(t *testing.T, db **store.Store, path, token string, started time.Time) string {
	t.Helper()
	ended := time.Now().UTC()
	if db == nil || *db == nil {
		return "fixture inspection unavailable"
	}
	if err := (*db).Close(); err != nil {
		return "fixture close failed"
	}
	*db = nil
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	inspection, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "fixture inspection failed"
	}
	defer inspection.Close()
	var created, seen, expires string
	var revoked, epochMatches bool
	digest := sha256.Sum256([]byte(token))
	if err = inspection.QueryRowContext(t.Context(), `SELECT created_at,last_seen_at,expires_at,revoked_at IS NOT NULL,
 dataset_epoch=(SELECT dataset_epoch FROM sync_state WHERE singleton=1) FROM sessions WHERE token_hash=?`, hex.EncodeToString(digest[:])).
		Scan(&created, &seen, &expires, &revoked, &epochMatches); err != nil {
		return "fixture session inspection failed"
	}
	creation, firstErr := time.Parse(time.RFC3339Nano, created)
	activity, secondErr := time.Parse(time.RFC3339Nano, seen)
	expiry, thirdErr := time.Parse(time.RFC3339Nano, expires)
	if firstErr != nil || secondErr != nil || thirdErr != nil {
		return "fixture session timestamps are invalid"
	}
	return fmt.Sprintf("clock comparisons: end_before_start=%t start_before_creation=%t start_before_activity=%t end_before_activity=%t start_at_or_after_expiry=%t end_at_or_after_expiry=%t revoked=%t epoch_matches=%t",
		ended.Before(started), started.Before(creation), started.Before(activity), ended.Before(activity), !started.Before(expiry), !ended.Before(expiry), revoked, epochMatches)
}

func TestMediaFixtureSessionDiagnosticIsMetadataOnly(t *testing.T) {
	fixture := newMediaHTTPFixture(t)
	token := fixture.cookie.Value
	value := fixture.diagnoseSession(token, time.Now().UTC().Add(time.Minute))
	for _, expected := range []string{"clock comparisons:", "end_before_start=true", "revoked=false", "epoch_matches=true"} {
		if !strings.Contains(value, expected) {
			t.Fatal("diagnostic omitted a safe clock or session relationship")
		}
	}
	digest := sha256.Sum256([]byte(token))
	for _, private := range []string{token, hex.EncodeToString(digest[:]), fixture.owner.ID, fixture.databasePath, changedPassword, "NeverPublishUnreviewedMediaOCR"} {
		if strings.Contains(value, private) {
			t.Fatal("diagnostic exposed a private fixture value")
		}
	}
}

func TestMediaFixtureSessionDiagnosticReportsActualRevocation(t *testing.T) {
	fixture := newMediaHTTPFixture(t)
	token := fixture.cookie.Value
	if _, err := fixture.auth.Logout(t.Context(), token, "fixture-diagnostic-logout"); err != nil {
		t.Fatal(err)
	}
	value := fixture.diagnoseSession(token, time.Now().UTC())
	if !strings.Contains(value, "revoked=true") || !strings.Contains(value, "epoch_matches=true") || strings.Contains(value, token) {
		t.Fatal("diagnostic did not report revocation safely")
	}
}

func TestMediaFixtureCredentialsDoNotRunDiagnosticOnSuccess(t *testing.T) {
	fixture := newMediaHTTPFixture(t)
	calls := 0
	cookie, csrf := testCredentials(t, fixture.auth, changedPassword, func(string, time.Time) string {
		calls++
		return "unexpected diagnostic"
	})
	if cookie == nil || cookie.Value == "" || csrf == "" || calls != 0 {
		t.Fatal("successful credential creation ran a failure diagnostic")
	}
}

func TestMediaFixtureCredentialsDiagnoseActualCSRFClockFailure(t *testing.T) {
	const childFlag = "HOMEBOX_FIXTURE_CSRF_DIAGNOSTIC_CHILD"
	if os.Getenv(childFlag) == "1" {
		fixture := newMediaHTTPFixture(t)
		if diagnostic := fixture.diagnoseSession(fixture.cookie.Value, time.Now().UTC()); !strings.Contains(diagnostic, "epoch_matches=true") {
			t.Fatal("failed to close and inspect the disposable fixture")
		}
		raw, err := sql.Open("sqlite", fixture.databasePath)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := raw.ExecContext(t.Context(), `CREATE TRIGGER future_fixture_activity AFTER INSERT ON sessions BEGIN
 UPDATE sessions SET last_seen_at='9999-12-31T23:59:59Z' WHERE id=NEW.id; END`)
		if err = errors.Join(writeErr, raw.Close()); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(t.Context(), store.Config{Path: fixture.databasePath})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if db != nil {
				_ = db.Close()
			}
		})
		auth, err := db.NewAuth(store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
		if err != nil {
			t.Fatal(err)
		}
		testCredentials(t, auth, changedPassword, func(token string, started time.Time) string {
			return diagnoseFixtureSession(t, &db, fixture.databasePath, token, started)
		})
		t.Fatal("future session activity unexpectedly authenticated")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "-test.run=^TestMediaFixtureCredentialsDiagnoseActualCSRFClockFailure$", "-test.v")
	command.Env = append(os.Environ(), childFlag+"=1")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("expected the intentionally failing child test")
	}
	text := string(output)
	for _, expected := range []string{"fixture CSRF: invalid or expired credentials", "start_before_activity=true", "end_before_activity=true", "revoked=false", "epoch_matches=true"} {
		if !strings.Contains(text, expected) {
			t.Fatal("child failure omitted a safe real-session diagnostic", expected)
		}
	}
	for _, private := range []string{changedPassword, "private-storage", "NeverPublishUnreviewedMediaOCR"} {
		if strings.Contains(text, private) {
			t.Fatal("child failure exposed a private fixture value")
		}
	}
}

func TestMediaFixtureSessionDiagnosticFailsClosedWithoutMatchingSession(t *testing.T) {
	fixture := newMediaHTTPFixture(t)
	value := fixture.diagnoseSession("private-nonexistent-session", time.Now().UTC())
	if value != "fixture session inspection failed" || strings.Contains(value, fixture.databasePath) {
		t.Fatal("missing session was misdiagnosed or exposed a private path")
	}
	if value := diagnoseFixtureSession(t, nil, "private-path", "private-token", time.Now().UTC()); value != "fixture inspection unavailable" {
		t.Fatal("missing Store returned an unsafe diagnostic")
	}
}
