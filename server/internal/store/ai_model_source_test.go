package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"homebox/internal/embedding"
)

func seedAIModelSource(t *testing.T, s *Store, key string) {
	t.Helper()
	execSQL(t, s.db, `INSERT INTO ai_model_registry(model_key,model_id,revision,preprocess_version,dimension,sha256,active)
 VALUES(?,?,'revision/😀',?,512,?,1)`, key, "model\x00家", "preprocess\x00家", strings.Repeat("a", 64))
}

func snapshotAIModelSource(t *testing.T, s *Store, key string) string {
	t.Helper()
	return scalar[string](t, s.db, `SELECT json_array(hex(CAST(model_key AS BLOB)),hex(CAST(model_id AS BLOB)),
 hex(CAST(revision AS BLOB)),hex(CAST(preprocess_version AS BLOB)),dimension,hex(CAST(sha256 AS BLOB)),active)
 FROM ai_model_registry WHERE model_key=?`, key)
}

func snapshotAIModelRegistry(t *testing.T, s *Store) string {
	t.Helper()
	return scalar[string](t, s.db, `SELECT json_group_array(json_array(hex(CAST(model_key AS BLOB)),hex(CAST(model_id AS BLOB)),
 hex(CAST(revision AS BLOB)),hex(CAST(preprocess_version AS BLOB)),dimension,hex(CAST(sha256 AS BLOB)),active))
 FROM (SELECT model_key,model_id,revision,preprocess_version,dimension,sha256,active FROM ai_model_registry ORDER BY model_key)`)
}

func TestAIModelSourcesReadCompleteBoundedRegistryAndWithholdCorruption(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	empty, err := auth.ReadAIModelSources(t.Context(), token)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("empty registry was not returned as an explicit empty collection", empty, err)
	}
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 498; i++ {
		if _, err = tx.ExecContext(t.Context(), `INSERT INTO ai_model_registry(model_key,model_id,revision,preprocess_version,dimension,sha256,active)
 VALUES(?,?,'revision','preprocess',512,?,?)`, fmt.Sprintf("model-%04d", i), "model-id", strings.Repeat("a", 64), i%2); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	seedAIModelSource(t, s, "\x00家")
	seedAIModelSource(t, s, strings.Repeat("😀", 256))
	before := domainState(t, s)
	registryBefore := snapshotAIModelRegistry(t, s)
	sources, err := auth.ReadAIModelSources(t.Context(), token)
	if err != nil || len(sources) != 500 || sources[0].ModelKey != "\x00家" || sources[len(sources)-1].ModelKey != strings.Repeat("😀", 256) {
		t.Fatal("complete bounded registry lost exact first/last identities", len(sources), err)
	}
	for i := 1; i < len(sources); i++ {
		if sources[i-1].ModelKey >= sources[i].ModelKey {
			t.Fatal("registry order is not exact UTF-8 byte order", i)
		}
	}
	after := domainState(t, s)
	for _, table := range []string{"ai_jobs", "ai_review_entries", "items", "media", "search_documents", "current_projections", "projection_revisions", "sync_changes", "mutation_events"} {
		if before[table] != after[table] {
			t.Fatal("registry collection read changed unrelated data", table)
		}
	}
	if snapshotAIModelRegistry(t, s) != registryBefore {
		t.Fatal("registry collection read changed actual model claims")
	}
	execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER ai_model_add_after_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO ai_model_registry(model_key,model_id,revision,preprocess_version,dimension,sha256,active)
 VALUES('zz-trigger','id','revision','preprocess',512,'%s',1); END`, strings.Repeat("a", 64)))
	before = domainState(t, s)
	if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrDomainState) || values != nil {
		t.Fatal("a late 501st source returned a truncated prefix", len(values), err)
	}
	requireDomainState(t, s, before)
	if count := scalar[int](t, s.db, "SELECT COUNT(*) FROM ai_model_registry"); count != 500 || snapshotAIModelRegistry(t, s) != registryBefore {
		t.Fatal("failed collection read retained a late source or changed existing claims", count)
	}
	execSQL(t, s.db, "DROP TRIGGER ai_model_add_after_activity")
	seedAIModelSource(t, s, "zz-extra")
	before = domainState(t, s)
	registryBefore = snapshotAIModelRegistry(t, s)
	if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrDomainState) || values != nil {
		t.Fatal("oversized registry returned a truncated prefix", len(values), err)
	}
	requireDomainState(t, s, before)
	if count := scalar[int](t, s.db, "SELECT COUNT(*) FROM ai_model_registry"); count != 501 || snapshotAIModelRegistry(t, s) != registryBefore {
		t.Fatal("oversized read changed retained models", count)
	}
	execSQL(t, s.db, "DELETE FROM ai_model_registry WHERE model_key='zz-extra'; UPDATE ai_model_registry SET sha256='corrupt' WHERE model_key='model-0497'")
	before = domainState(t, s)
	registryBefore = snapshotAIModelRegistry(t, s)
	if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrDomainState) || values != nil {
		t.Fatal("corrupt source returned a partial registry", len(values), err)
	}
	requireDomainState(t, s, before)
	if snapshotAIModelRegistry(t, s) != registryBefore {
		t.Fatal("corrupt registry was silently repaired")
	}
}

func TestAIModelSourcesDoNotSkipAnInvalidEmptyFirstKey(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	seedAIModelSource(t, s, "valid")
	seedAIModelSource(t, s, "")
	before := domainState(t, s)
	if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrDomainState) || values != nil {
		t.Fatal("an invalid empty first identity was skipped", values, err)
	}
	requireDomainState(t, s, before)
	if value, err := auth.ReadAIModelSource(t.Context(), token, "valid"); err != nil || value.ModelKey != "valid" {
		t.Fatal("an unrelated invalid source was silently adopted or deleted", value, err)
	}
}

func TestAIModelSourcesReadAfterActivity(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	seedAIModelSource(t, s, "model")
	execSQL(t, s.db, `CREATE TRIGGER ai_model_collection_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN
 UPDATE ai_model_registry SET revision='after-activity' WHERE model_key='model'; END`)
	values, err := auth.ReadAIModelSources(t.Context(), token)
	if err != nil || len(values) != 1 || values[0].ModelRevision != "after-activity" {
		t.Fatal("model collection was read before session activity", values, err)
	}
}

func TestAIModelSourceReadsExactRegistryClaimsWithoutInventingAManifest(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	keys := []string{"model", "model/家\x00😀", strings.Repeat("😀", 256), ".", ".."}
	for _, key := range keys {
		seedAIModelSource(t, s, key)
	}
	execSQL(t, s.db, "UPDATE ai_model_registry SET active=0,dimension=1 WHERE model_key='.'")
	execSQL(t, s.db, "UPDATE ai_model_registry SET dimension=4096 WHERE model_key='..'")
	before := domainState(t, s)
	modelsBefore := make(map[string]string, len(keys))
	for _, key := range keys {
		modelsBefore[key] = snapshotAIModelSource(t, s, key)
		value, err := auth.ReadAIModelSource(t.Context(), token, key)
		if err != nil || value.ModelKey != key || value.ModelID != "model\x00家" || value.ModelRevision != "revision/😀" ||
			value.PreprocessVersion != "preprocess\x00家" || value.SHA256 != strings.Repeat("a", 64) {
			t.Fatal("exact registry claim changed", err)
		}
		if key == "." && (value.Active || value.Dimension != 1) || key == ".." && (!value.Active || value.Dimension != 4096) ||
			key != "." && key != ".." && (!value.Active || value.Dimension != 512) {
			t.Fatal("registry state or dimension changed", value)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, invented := range []string{`"revision":`, `"manifest_version":`, `"assets":`, `"normalization":`, `"verified":`, `"path":`} {
			if strings.Contains(string(encoded), invented) {
				t.Fatal("registry diagnostic invented an artifact or concurrency proof", invented)
			}
		}
	}
	after := domainState(t, s)
	for _, table := range []string{"ai_jobs", "ai_review_entries", "items", "media", "search_documents", "current_projections", "projection_revisions", "sync_changes", "mutation_events"} {
		if before[table] != after[table] {
			t.Fatal("registry read changed source or projections", table)
		}
	}
	for _, key := range keys {
		if snapshotAIModelSource(t, s, key) != modelsBefore[key] {
			t.Fatal("registry read changed an actual model claim")
		}
	}
	if count := scalar[int](t, s.db, "SELECT COUNT(*) FROM ai_model_registry"); count != len(keys) {
		t.Fatal("registry read changed the model inventory", count)
	}
}

func TestAIModelSourceDoesNotAuthorizeOrInferEmbeddingProvenance(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	seedAIModelSource(t, s, "model-key")
	execSQL(t, s.db, "UPDATE ai_model_registry SET dimension=3 WHERE model_key='model-key'")
	stored, err := auth.ReadAIModelSource(t.Context(), token, "model-key")
	if err != nil {
		t.Fatal(err)
	}
	model := embedding.Model{Key: stored.ModelKey, ID: stored.ModelID, Revision: stored.ModelRevision,
		PreprocessVersion: stored.PreprocessVersion, Dimension: int(stored.Dimension), SHA256: stored.SHA256}
	claim := embedding.Binding{Model: model, Source: embedding.Source{Kind: embedding.SourceQuery}}
	if _, err = embedding.New(claim, claim, []float32{0.6, 0.8, 0}); err != nil {
		t.Fatal("valid source fields could not bind a normalized query", err)
	}
	execSQL(t, s.db, "UPDATE ai_model_registry SET preprocess_version='new-version' WHERE model_key='model-key'")
	current, err := auth.ReadAIModelSource(t.Context(), token, "model-key")
	if err != nil {
		t.Fatal(err)
	}
	expected := claim
	expected.Model.PreprocessVersion = current.PreprocessVersion
	if _, err = embedding.New(claim, expected, []float32{0.6, 0.8, 0}); !errors.Is(err, embedding.ErrBindingMismatch) {
		t.Fatal("a stale model interpretation was accepted against the newer registry claim", err)
	}
	// Both records are claims only: this test does not open or verify model bytes.
}

func TestAIModelSourceRejectsCorruptRetainedFields(t *testing.T) {
	for _, failure := range []struct{ name, statement string }{
		{"invalid model ID", "UPDATE ai_model_registry SET model_id=CAST(X'ff' AS TEXT) WHERE model_key='model'"},
		{"empty model ID", "UPDATE ai_model_registry SET model_id='' WHERE model_key='model'"},
		{"oversized model ID", "UPDATE ai_model_registry SET model_id=printf('%.*c',129,'x') WHERE model_key='model'"},
		{"invalid revision", "UPDATE ai_model_registry SET revision=CAST(X'ff' AS TEXT) WHERE model_key='model'"},
		{"empty revision", "UPDATE ai_model_registry SET revision='' WHERE model_key='model'"},
		{"oversized revision", "UPDATE ai_model_registry SET revision=printf('%.*c',129,'x') WHERE model_key='model'"},
		{"invalid preprocessing", "UPDATE ai_model_registry SET preprocess_version=CAST(X'ff' AS TEXT) WHERE model_key='model'"},
		{"empty preprocessing", "UPDATE ai_model_registry SET preprocess_version='' WHERE model_key='model'"},
		{"oversized preprocessing", "UPDATE ai_model_registry SET preprocess_version=printf('%.*c',129,'x') WHERE model_key='model'"},
		{"zero dimension", "PRAGMA ignore_check_constraints=ON; UPDATE ai_model_registry SET dimension=0 WHERE model_key='model'; PRAGMA ignore_check_constraints=OFF"},
		{"oversized dimension", "UPDATE ai_model_registry SET dimension=4097 WHERE model_key='model'"},
		{"unsafe dimension", "UPDATE ai_model_registry SET dimension=9007199254740992 WHERE model_key='model'"},
		{"invalid digest", "UPDATE ai_model_registry SET sha256='PrivatePathOrError' WHERE model_key='model'"},
		{"uppercase digest", "UPDATE ai_model_registry SET sha256=printf('%.*c',64,'A') WHERE model_key='model'"},
		{"oversized digest", "UPDATE ai_model_registry SET sha256=printf('%.*c',65,'a') WHERE model_key='model'"},
		{"invalid active flag", "PRAGMA ignore_check_constraints=ON; UPDATE ai_model_registry SET active=2 WHERE model_key='model'; PRAGMA ignore_check_constraints=OFF"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			s, auth, _, _, token := completedAuthFixture(t)
			seedAIModelSource(t, s, "model")
			execSQL(t, s.db, failure.statement)
			before := domainState(t, s)
			modelBefore := snapshotAIModelSource(t, s, "model")
			if value, err := auth.ReadAIModelSource(t.Context(), token, "model"); !errors.Is(err, ErrDomainState) || !reflect.DeepEqual(value, AIModelSource{}) {
				t.Fatal("invalid registry data produced a partial model", value, err)
			}
			requireDomainState(t, s, before)
			if snapshotAIModelSource(t, s, "model") != modelBefore {
				t.Fatal("invalid registry data was silently changed")
			}
		})
	}
}

func TestAIModelSourceReadsAfterActivityAndRechecksAuthorization(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	seedAIModelSource(t, s, "model")
	if value, err := auth.ReadAIModelSource(t.Context(), "invalid-token", "model"); !errors.Is(err, ErrAuthentication) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("an unauthenticated request read a model", value, err)
	}
	if values, err := auth.ReadAIModelSources(t.Context(), "invalid-token"); !errors.Is(err, ErrAuthentication) || values != nil {
		t.Fatal("an unauthenticated request read the model registry", values, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	if value, err := auth.ReadAIModelSource(t.Context(), token, "model"); !errors.Is(err, ErrPasswordChangeRequired) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("an incomplete session read a model", value, err)
	}
	if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrPasswordChangeRequired) || values != nil {
		t.Fatal("an incomplete session read the model registry", values, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=0")
	execSQL(t, s.db, `CREATE TRIGGER ai_model_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN
 UPDATE ai_model_registry SET revision='after-activity' WHERE model_key='model'; END`)
	value, err := auth.ReadAIModelSource(t.Context(), token, "model")
	if err != nil || value.ModelRevision != "after-activity" {
		t.Fatal("registry was read before session activity", value, err)
	}
	execSQL(t, s.db, "DROP TRIGGER ai_model_activity")
	for _, failure := range []struct {
		name, timing, statement string
		want                    error
	}{
		{"ignored activity", "BEFORE", "SELECT RAISE(IGNORE)", ErrDomainState},
		{"revoked", "AFTER", "UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id", ErrAuthentication},
		{"epoch", "AFTER", "UPDATE sync_state SET dataset_epoch='changed-during-model-read' WHERE singleton=1", ErrAuthentication},
		{"password", "AFTER", "UPDATE admin_accounts SET must_change_password=1", ErrPasswordChangeRequired},
		{"invalid source", "AFTER", "UPDATE ai_model_registry SET sha256='not-a-digest' WHERE model_key='model'", ErrDomainState},
	} {
		t.Run(failure.name, func(t *testing.T) {
			execSQL(t, s.db, "CREATE TRIGGER ai_model_late "+failure.timing+" UPDATE OF last_seen_at ON sessions BEGIN "+failure.statement+"; END")
			defer execSQL(t, s.db, "DROP TRIGGER ai_model_late")
			before := domainState(t, s)
			modelBefore := snapshotAIModelSource(t, s, "model")
			if value, err := auth.ReadAIModelSource(t.Context(), token, "model"); !errors.Is(err, failure.want) || !reflect.DeepEqual(value, AIModelSource{}) {
				t.Fatal("late failure returned a registry source", value, err)
			}
			if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, failure.want) || values != nil {
				t.Fatal("late failure returned a registry collection", values, err)
			}
			requireDomainState(t, s, before)
			if snapshotAIModelSource(t, s, "model") != modelBefore {
				t.Fatal("failed read retained a triggered registry change")
			}
		})
	}
	execSQL(t, s.db, "CREATE TABLE ai_model_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT")
	execSQL(t, s.db, `CREATE TRIGGER ai_model_commit AFTER UPDATE OF last_seen_at ON sessions BEGIN
 INSERT INTO ai_model_guard VALUES('missing'); UPDATE ai_model_registry SET revision='rolled-back' WHERE model_key='model'; END`)
	before := domainState(t, s)
	modelBefore := snapshotAIModelSource(t, s, "model")
	if value, err := auth.ReadAIModelSource(t.Context(), token, "model"); err == nil || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("failed commit returned model data", value, err)
	}
	if values, err := auth.ReadAIModelSources(t.Context(), token); err == nil || values != nil {
		t.Fatal("failed commit returned a registry collection", values, err)
	}
	requireDomainState(t, s, before)
	if snapshotAIModelSource(t, s, "model") != modelBefore {
		t.Fatal("failed commit retained a triggered model change")
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM ai_model_guard") != 0 {
		t.Fatal("failed commit retained its deferred row")
	}
}

func TestAIModelSourceRejectsInvalidInputAndPreservesMissingSource(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	seedAIModelSource(t, s, "model")
	for _, key := range []string{"", strings.Repeat("x", 257), strings.Repeat("😀", 257), string([]byte{0xff})} {
		if value, err := auth.ReadAIModelSource(t.Context(), token, key); !errors.Is(err, ErrDomainInput) || !reflect.DeepEqual(value, AIModelSource{}) {
			t.Fatal("invalid model identity was accepted", value, err)
		}
	}
	if value, err := auth.ReadAIModelSource(t.Context(), token, "missing"); !errors.Is(err, ErrNotFound) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("missing model was invented", value, err)
	}
	if value, err := auth.ReadAIModelSource(t.Context(), "invalid-token", "missing"); !errors.Is(err, ErrAuthentication) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("missing-model existence was exposed without authorization", value, err)
	}
	var absent *Auth
	if values, err := absent.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrDomainInput) || values != nil {
		t.Fatal("absent authenticator returned a model collection", values, err)
	}
	if values, err := auth.ReadAIModelSources(nil, token); !errors.Is(err, ErrDomainInput) || values != nil {
		t.Fatal("nil context returned a model collection", values, err)
	}
	if value, err := absent.ReadAIModelSource(t.Context(), token, "model"); !errors.Is(err, ErrDomainInput) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("absent authenticator returned a model", value, err)
	}
	if value, err := auth.ReadAIModelSource(nil, token, "model"); !errors.Is(err, ErrDomainInput) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("nil context returned a model", value, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if values, err := auth.ReadAIModelSources(ctx, token); !errors.Is(err, context.Canceled) || values != nil {
		t.Fatal("canceled context returned a model collection", values, err)
	}
	if value, err := auth.ReadAIModelSource(ctx, token, "model"); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("canceled context returned a model", value, err)
	}
}

func TestAIModelSourceRejectsCollationSubstitution(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	execSQL(t, s.db, `ALTER TABLE ai_model_registry RENAME TO original_registry;
 CREATE TABLE ai_model_registry(model_key TEXT PRIMARY KEY COLLATE NOCASE,model_id TEXT NOT NULL,revision TEXT NOT NULL,
 preprocess_version TEXT NOT NULL,dimension INTEGER NOT NULL,sha256 TEXT NOT NULL,active INTEGER NOT NULL) STRICT`)
	seedAIModelSource(t, s, "MODEL")
	if value, err := auth.ReadAIModelSource(t.Context(), token, "model"); !errors.Is(err, ErrDomainState) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("nonbinary collation substituted a different model key", value, err)
	}
	if value, err := auth.ReadAIModelSource(t.Context(), token, "MODEL"); err != nil || value.ModelKey != "MODEL" {
		t.Fatal("an exact model key could not be read", value, err)
	}
	seedAIModelSource(t, s, "a")
	seedAIModelSource(t, s, "B")
	if values, err := auth.ReadAIModelSources(t.Context(), token); !errors.Is(err, ErrDomainState) || values != nil {
		t.Fatal("a nonbinary registry ordering was accepted", values, err)
	}
}

func TestAIModelSourceConcurrentUpdatesRemainAtomic(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	seedAIModelSource(t, s, "model")
	execSQL(t, s.db, "UPDATE ai_model_registry SET revision='a',preprocess_version='prep-a',dimension=1,sha256=? WHERE model_key='model'", strings.Repeat("a", 64))
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		close(started)
		for i := 0; i < 40; i++ {
			revision, preprocessing, dimension, digest := "a", "prep-a", 1, strings.Repeat("a", 64)
			if i%2 == 1 {
				revision, preprocessing, dimension, digest = "b", "prep-b", 4096, strings.Repeat("b", 64)
			}
			if _, err := s.db.ExecContext(t.Context(), `UPDATE ai_model_registry SET revision=?,preprocess_version=?,dimension=?,sha256=? WHERE model_key='model'`,
				revision, preprocessing, dimension, digest); err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	defer func() {
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}()
	<-started
	for i := 0; i < 40; i++ {
		value, err := auth.ReadAIModelSource(t.Context(), token, "model")
		if err != nil {
			t.Fatal("concurrent registry read failed", err)
		}
		validA := value.ModelRevision == "a" && value.PreprocessVersion == "prep-a" && value.Dimension == 1 && value.SHA256 == strings.Repeat("a", 64)
		validB := value.ModelRevision == "b" && value.PreprocessVersion == "prep-b" && value.Dimension == 4096 && value.SHA256 == strings.Repeat("b", 64)
		if !validA && !validB {
			t.Fatal("registry read combined different source transactions", value)
		}
	}
}

func TestAIModelSourceMissingTableWithholdsDataAndRollsBackActivity(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	execSQL(t, s.db, "DROP TABLE ai_model_registry")
	before := domainState(t, s)
	if value, err := auth.ReadAIModelSource(t.Context(), token, "model"); err == nil || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("missing registry schema returned model data", value, err)
	}
	if values, err := auth.ReadAIModelSources(t.Context(), token); err == nil || values != nil {
		t.Fatal("missing registry schema returned a model collection", values, err)
	}
	requireDomainState(t, s, before)
}

func TestAIModelSourceCancellationWhileWaitingForSQLite(t *testing.T) {
	s, auth, _, _, token := completedAuthFixture(t)
	held, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	values, err := auth.ReadAIModelSources(ctx, token)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || values != nil {
		t.Fatal("canceled waiting read returned a model collection", values, err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	value, err := auth.ReadAIModelSource(ctx, token, "model")
	if !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(value, AIModelSource{}) {
		t.Fatal("canceled waiting read returned registry data", value, err)
	}
}

type fuzzAIModelRow struct {
	key, id, revision, preprocessing, digest string
	dimension, active                        int64
	nullMask                                 uint8
}

func (row fuzzAIModelRow) Scan(dest ...any) error {
	text := func(value string, bit uint8) sql.NullString {
		return sql.NullString{String: value, Valid: row.nullMask&bit == 0}
	}
	*dest[0].(*sql.NullString) = text(row.key, 1)
	*dest[1].(*sql.NullString) = text(row.id, 2)
	*dest[2].(*sql.NullString) = text(row.revision, 4)
	*dest[3].(*sql.NullString) = text(row.preprocessing, 8)
	*dest[4].(*int64) = row.dimension
	*dest[5].(*sql.NullString) = text(row.digest, 16)
	*dest[6].(*int64) = row.active
	return nil
}

func FuzzAIModelSource(f *testing.F) {
	f.Add("model", "id", "revision", "preprocess", strings.Repeat("a", 64), int64(512), int64(1), uint8(0))
	f.Add("\x00😀", "id", "revision", "preprocess", strings.Repeat("b", 64), int64(1), int64(0), uint8(0))
	f.Add("\xff", "id", "revision", "preprocess", "bad", int64(-1), int64(2), uint8(31))
	f.Fuzz(func(t *testing.T, key, id, revision, preprocessing, digest string, dimension, active int64, nullMask uint8) {
		if len(key) > 2048 || len(id) > 1024 || len(revision) > 1024 || len(preprocessing) > 1024 || len(digest) > 1024 {
			t.Skip()
		}
		value, err := scanAIModelSource(fuzzAIModelRow{key, id, revision, preprocessing, digest, dimension, active, nullMask})
		if err != nil {
			if !errors.Is(err, ErrDomainState) || value != (AIModelSource{}) {
				t.Fatal("invalid model fields returned unsafe data")
			}
			return
		}
		if nullMask&31 != 0 || value.ModelKey != key || value.ModelID != id || value.ModelRevision != revision ||
			value.PreprocessVersion != preprocessing || value.Dimension != dimension || value.SHA256 != digest || value.Active != (active == 1) ||
			!utf8.ValidString(key) || utf8.RuneCountInString(key) < 1 || utf8.RuneCountInString(key) > 256 ||
			!utf8.ValidString(id) || utf8.RuneCountInString(id) < 1 || utf8.RuneCountInString(id) > 128 ||
			!utf8.ValidString(revision) || utf8.RuneCountInString(revision) < 1 || utf8.RuneCountInString(revision) > 128 ||
			!utf8.ValidString(preprocessing) || utf8.RuneCountInString(preprocessing) < 1 || utf8.RuneCountInString(preprocessing) > 128 ||
			dimension < 1 || dimension > 4096 || (active != 0 && active != 1) || len(digest) != 64 {
			t.Fatal("model source accepted an invalid or changed field")
		}
		for _, character := range digest {
			if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
				t.Fatal("model source accepted a noncanonical digest")
			}
		}
	})
}
