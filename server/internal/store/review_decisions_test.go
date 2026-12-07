package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReviewFreeTextDecisionPublishesOnlyExplicitlyApprovedValues(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review decision owner"})
	inventory, err := NewInventory(auth)
	if err != nil {
		t.Fatal(err)
	}
	unit, err := inventory.CreateUnit(t.Context(), token, "review-decision-unit", item.ID, item.Revision, UnitCreate{})
	if err != nil {
		t.Fatal(err)
	}
	item = getCatalogItem(t, catalog, token, item.ID)
	seedSyncReviewSource(t, s, item.ID, "review-decision", "keyword", "needs_review", "PrivateCandidateOCR", nil, nil, nil, nil)
	search := func(table, column, id string) string {
		t.Helper()
		return scalar[string](t, s.db, "SELECT reviewed_ai FROM "+table+" WHERE "+column+"=?", id)
	}
	checkFTS := func(raw, corrected int) {
		t.Helper()
		for _, table := range []string{"search_fts", "unit_search_fts"} {
			for term, want := range map[string]int{"PrivateCandidateOCR": raw, "CorrectedApprovedText": corrected} {
				if got := scalar[int](t, s.db, "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", term); got != want {
					t.Fatal("FTS did not reflect the explicit review", table, term, got, want)
				}
			}
		}
	}
	checkFTS(0, 0)
	if strings.Contains(search("search_documents", "item_id", item.ID), "PrivateCandidateOCR") ||
		strings.Contains(search("unit_search_documents", "unit_id", unit.ID), "PrivateCandidateOCR") {
		t.Fatal("pending candidate was indexed before review")
	}
	request := ReviewDecision{Action: "accept", ItemRevision: item.Revision}
	accepted, err := reviews.Decide(t.Context(), token, "review-decision-accept", "review-decision", 1, request)
	if err != nil || accepted.Revision != 2 || accepted.State != "accepted" || accepted.EffectiveValue == nil || *accepted.EffectiveValue != "PrivateCandidateOCR" {
		t.Fatal("explicit acceptance did not publish actual candidate", accepted, err)
	}
	if !strings.Contains(search("search_documents", "item_id", item.ID), "PrivateCandidateOCR") ||
		!strings.Contains(search("unit_search_documents", "unit_id", unit.ID), "PrivateCandidateOCR") {
		t.Fatal("approved candidate did not reach both actual search scopes")
	}
	checkFTS(1, 0)
	item = getCatalogItem(t, catalog, token, item.ID)
	correction := "CorrectedApprovedText"
	corrected, err := reviews.Decide(t.Context(), token, "review-decision-correct", accepted.ID, accepted.Revision,
		ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &correction})
	if err != nil || corrected.Revision != 3 || corrected.State != "corrected" || corrected.EffectiveValue == nil || *corrected.EffectiveValue != correction ||
		corrected.RawValue != "PrivateCandidateOCR" {
		t.Fatal("explicit correction did not preserve original raw source", corrected, err)
	}
	for _, value := range []string{search("search_documents", "item_id", item.ID), search("unit_search_documents", "unit_id", unit.ID)} {
		if !strings.Contains(value, correction) || strings.Contains(value, "PrivateCandidateOCR") {
			t.Fatal("corrected search retained superseded raw text", value)
		}
	}
	checkFTS(0, 1)
	item = getCatalogItem(t, catalog, token, item.ID)
	rejected, err := reviews.Decide(t.Context(), token, "review-decision-reject", corrected.ID, corrected.Revision,
		ReviewDecision{Action: "reject", ItemRevision: item.Revision})
	if err != nil || rejected.Revision != 4 || rejected.State != "rejected" || rejected.EffectiveValue != nil ||
		rejected.CorrectedValue == nil || *rejected.CorrectedValue != correction {
		t.Fatal("explicit rejection did not preserve review history and redact effective value", rejected, err)
	}
	for _, value := range []string{search("search_documents", "item_id", item.ID), search("unit_search_documents", "unit_id", unit.ID)} {
		if strings.Contains(value, correction) || strings.Contains(value, "PrivateCandidateOCR") {
			t.Fatal("rejected text remained in actual search", value)
		}
	}
	checkFTS(0, 0)
	projection := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='ai_review' AND entity_id=?", rejected.ID)
	if strings.Contains(projection, "PrivateCandidateOCR") || strings.Contains(projection, correction) ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM mutation_events WHERE operation='patch_ai_reviews_id' AND json_extract(result_json,'$.id')=?", rejected.ID) != 3 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='ai_review' AND entity_id=?", rejected.ID) != 3 {
		t.Fatal("decision audit, independent projection or frozen changes were incomplete")
	}
	if replay, err := reviews.Decide(t.Context(), token, "review-decision-accept", "review-decision", 1, request); err != nil || !reflect.DeepEqual(replay, accepted) {
		t.Fatal("original decision replay was rebased to newer review state", replay, err)
	}
	request.Action = "reject"
	if result, err := reviews.Decide(t.Context(), token, "review-decision-accept", "review-decision", 1, request); !errors.Is(err, ErrIdempotencyConflict) || result != (Review{}) {
		t.Fatal("a reused key accepted different review intent", result, err)
	}
}

func TestReviewFreeTextDecisionRejectsStaleProofsAndUnreviewedIntent(t *testing.T) {
	for _, failure := range []string{"review revision", "item revision", "wrong field", "missing correction", "empty correction", "unexpected correction", "invalid correction", "newer history", "newer snapshot", "missing review counter", "missing owner counter", "invalid review projection", "invalid owner projection", "invalid search projection"} {
		t.Run(failure, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review precondition owner"})
			field := "specification"
			if failure == "wrong field" {
				field = "category"
			}
			seedSyncReviewSource(t, s, item.ID, "review", field, "needs_review", "private", nil, nil, nil, nil)
			revision := int64(1)
			input := ReviewDecision{Action: "accept", ItemRevision: item.Revision}
			want := error(ErrDomainInput)
			switch failure {
			case "review revision":
				revision, want = 2, ErrRevisionConflict
			case "item revision":
				input.ItemRevision, want = item.Revision+1, ErrRevisionConflict
			case "missing correction":
				input.Action = "correct"
			case "empty correction":
				input.Action, input.CorrectedValue = "correct", testPointer("")
			case "unexpected correction":
				input.CorrectedValue = testPointer("unexpected")
			case "invalid correction":
				input.Action, input.CorrectedValue = "correct", testPointer("\xff")
			case "newer history":
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('ai_review','review','delete',2,NULL,'2026-11-27T00:00:00Z')`)
				want = ErrDomainState
			case "newer snapshot":
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'review-history',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('review-history',0,'ai_review','review',2,'{}')`)
				want = ErrDomainState
			case "missing review counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='ai_review' AND entity_id='review'")
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='ai_review' AND entity_id='review'")
				want = ErrDomainState
			case "invalid review projection":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='ai_review' AND entity_id='review'")
				want = ErrDomainState
			case "invalid owner projection":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='item' AND entity_id=?", item.ID)
				want = ErrDomainState
			case "invalid search projection":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
				want = ErrDomainState
			case "missing owner counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item' AND entity_id=?", item.ID)
				want = ErrDomainState
			}
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "review-invalid-decision", "review", revision, input)
			if !errors.Is(err, want) || result != (Review{}) {
				t.Fatal("invalid decision returned an acknowledgement", failure, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewFreeTextDecisionRollsBackLateSourceAndOutboxDamage(t *testing.T) {
	for _, failure := range []struct {
		name, timing, statement string
		want                    error
	}{
		{"review source", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE ai_review_entries SET raw_value='Changed after approval' WHERE id='review'", ErrDomainState},
		{"review created", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE ai_review_entries SET created_at='changed' WHERE id='review'", ErrDomainState},
		{"review updated", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE ai_review_entries SET updated_at='changed' WHERE id='review'", ErrDomainState},
		{"item source", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE items SET name='Changed owner'", ErrDomainState},
		{"item updated", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE items SET updated_at='changed'", ErrDomainState},
		{"search cache", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE search_documents SET reviewed_ai='poisoned'", ErrDomainState},
		{"review frozen row", "AFTER UPDATE OF last_seen_at ON sessions", "DELETE FROM sync_changes WHERE entity_type='ai_review' AND entity_id='review'", ErrDomainState},
		{"duplicate frozen row", "AFTER UPDATE OF last_seen_at ON sessions", "INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) SELECT entity_type,entity_id,operation,entity_revision,projection_json,created_at FROM sync_changes WHERE entity_type='ai_review' AND entity_id='review'", ErrDomainState},
		{"ignored review write", "BEFORE UPDATE ON ai_review_entries", "SELECT RAISE(IGNORE)", ErrDomainState},
		{"ignored projection", "BEFORE INSERT ON current_projections WHEN NEW.entity_type='ai_review'", "SELECT RAISE(IGNORE)", ErrDomainState},
		{"ignored frozen row", "BEFORE INSERT ON sync_changes WHEN NEW.entity_type='ai_review'", "SELECT RAISE(IGNORE)", ErrDomainState},
		{"revoked session", "AFTER UPDATE OF last_seen_at ON sessions", "UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id", ErrAuthentication},
	} {
		t.Run(failure.name, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review rollback owner"})
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER review_decision_failure "+failure.timing+" BEGIN "+failure.statement+"; END")
			before := domainState(t, s)
			proofCount := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs")
			result, err := reviews.Decide(t.Context(), token, "review-rollback-decision", "review", 1, ReviewDecision{Action: "accept", ItemRevision: item.Revision})
			if !errors.Is(err, failure.want) || result != (Review{}) {
				t.Fatal("late decision damage leaked a result", failure.name, result, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs") != proofCount || scalar[int](t, s.db, "SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'private'") != 0 {
				t.Fatal("failed review retained a search proof or FTS term", failure.name)
			}
		})
	}
}

func TestReviewFreeTextDecisionSerializesCompetingOriginalProofs(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Concurrent review owner"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	type outcome struct {
		value Review
		err   error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, key := range []string{"review-concurrent-first", "review-concurrent-second"} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			value, err := reviews.Decide(t.Context(), token, key, "review", 1, ReviewDecision{Action: "accept", ItemRevision: item.Revision})
			results <- outcome{value, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	accepted, conflicted := 0, 0
	for result := range results {
		switch {
		case result.err == nil && result.value.Revision == 2:
			accepted++
		case errors.Is(result.err, ErrRevisionConflict) && result.value == (Review{}):
			conflicted++
		default:
			t.Fatal("concurrent original decisions were not serialized", result)
		}
	}
	if accepted != 1 || conflicted != 1 || scalar[int](t, s.db, "SELECT COUNT(*) FROM mutation_events WHERE operation='patch_ai_reviews_id'") != 1 {
		t.Fatal("concurrent review decisions were applied more than once")
	}
}

func TestReviewFreeTextDecisionChecksContextAndReplaysAfterOwnerRemoval(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Replay review owner"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	input := ReviewDecision{Action: "reject", ItemRevision: item.Revision}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if value, err := reviews.Decide(ctx, token, "review-canceled-decision", "review", 1, input); !errors.Is(err, context.Canceled) || value != (Review{}) {
		t.Fatal("canceled review decision returned a result", value, err)
	}
	result, err := reviews.Decide(t.Context(), token, "review-original-decision", "review", 1, input)
	if err != nil {
		t.Fatal(err)
	}
	current := getCatalogItem(t, catalog, token, item.ID)
	if _, err = catalog.Delete(t.Context(), token, "review-owner-delete", item.ID, current.Revision); err != nil {
		t.Fatal(err)
	}
	if replay, err := reviews.Decide(t.Context(), token, "review-original-decision", "review", 1, input); err != nil || !reflect.DeepEqual(replay, result) {
		t.Fatal("decision receipt could not reconcile after source removal", replay, err)
	}
	withQueryOnlySearchTx(t, s, func(tx *sql.Tx) {
		if _, err := loadReview(t.Context(), tx, "review"); !errors.Is(err, ErrNotFound) {
			t.Fatal("fixture did not remove the original review source", err)
		}
	})
}

func TestReviewFreeTextDecisionPublishesMissingProjectionsWithoutInventingRevisions(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Projection owner"})
	seedSyncReviewSource(t, s, item.ID, "review", "specification", "needs_review", "ApproveMe", nil, nil, nil, nil)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='ai_review' AND entity_id='review'")
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='search_doc' AND entity_id=?", projectionPair("item", item.ID))
	result, err := reviews.Decide(t.Context(), token, "review-missing-projections", "review", 1, ReviewDecision{Action: "accept", ItemRevision: item.Revision})
	if err != nil || result.Revision != 2 || result.EffectiveValue == nil || *result.EffectiveValue != "ApproveMe" {
		t.Fatal("explicit review did not publish actual authority", result, err)
	}
	for _, target := range []struct{ kind, id string }{{"ai_review", "review"}, {"item", item.ID}, {"search_doc", projectionPair("item", item.ID)}} {
		if got := scalar[int](t, s.db, "SELECT entity_revision FROM current_projections WHERE entity_type=? AND entity_id=?", target.kind, target.id); got != 2 {
			t.Fatal("missing projection did not use the independent retained counter", target, got)
		}
	}
}

func TestReviewFreeTextDecisionWithholdsDeferredCommitFailure(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review commit failure"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "NeverPublish", nil, nil, nil, nil)
	execSQL(t, s.db, "CREATE TABLE review_commit_guard(admin_id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT")
	execSQL(t, s.db, "CREATE TRIGGER fail_review_commit AFTER INSERT ON mutation_events WHEN NEW.operation='patch_ai_reviews_id' BEGIN INSERT INTO review_commit_guard VALUES('missing'); END")
	before := domainState(t, s)
	input := ReviewDecision{Action: "accept", ItemRevision: item.Revision}
	if result, err := reviews.Decide(t.Context(), token, "review-failed-commit", "review", 1, input); err == nil || result != (Review{}) {
		t.Fatal("failed COMMIT returned a successful review", result, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM review_commit_guard") != 0 || scalar[int](t, s.db, "SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'NeverPublish'") != 0 {
		t.Fatal("failed COMMIT retained an FTS entry or deferred guard")
	}
	execSQL(t, s.db, "DROP TRIGGER fail_review_commit")
	if result, err := reviews.Decide(t.Context(), token, "review-failed-commit", "review", 1, input); err != nil || result.Revision != 2 {
		t.Fatal("failed COMMIT did not release the original key and connection", result, err)
	}
}

func TestReviewFreeTextDecisionRejectsLateUnitDamage(t *testing.T) {
	for _, damage := range []struct{ name, statement string }{
		{"unit source", "UPDATE item_units SET notes='changed'"},
		{"unit search cache", "UPDATE unit_search_documents SET reviewed_ai='poisoned'"},
		{"unit search counter", "UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='search_doc' AND entity_id LIKE '[\"unit\",%'"},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Late unit owner"})
			inventory, err := NewInventory(auth)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = inventory.CreateUnit(t.Context(), token, "review-late-unit", item.ID, item.Revision, UnitCreate{}); err != nil {
				t.Fatal(err)
			}
			item = getCatalogItem(t, catalog, token, item.ID)
			seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER review_unit_damage AFTER UPDATE OF last_seen_at ON sessions BEGIN "+damage.statement+"; END")
			before := domainState(t, s)
			if result, err := reviews.Decide(t.Context(), token, "review-unit-damage", "review", 1, ReviewDecision{Action: "accept", ItemRevision: item.Revision}); !errors.Is(err, ErrDomainState) || result != (Review{}) {
				t.Fatal("late Unit damage returned a successful review", damage.name, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewFreeTextDecisionSnapshotsCorrectionBeforeFingerprint(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review input owner"})
	seedSyncReviewSource(t, s, item.ID, "review", "specification", "needs_review", "UnapprovedRaw", nil, nil, nil, nil)
	correction := "OriginalCorrection"
	input := ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &correction}
	clock := auth.now
	auth.now = func() time.Time {
		correction = "ChangedAfterFingerprint"
		return clock()
	}
	value, err := reviews.Decide(t.Context(), token, "review-original-correction", "review", 1, input)
	auth.now = clock
	if err != nil || value.EffectiveValue == nil || *value.EffectiveValue != "OriginalCorrection" ||
		!strings.Contains(projectedSearchText(t, s, "item", item.ID), "OriginalCorrection") ||
		strings.Contains(projectedSearchText(t, s, "item", item.ID), "ChangedAfterFingerprint") {
		t.Fatal("caller pointer changed the reviewed correction", value, err)
	}
	correction = "OriginalCorrection"
	if replay, err := reviews.Decide(t.Context(), token, "review-original-correction", "review", 1, input); err != nil || !reflect.DeepEqual(replay, value) {
		t.Fatal("original correction could not be reconciled", replay, err)
	}
}

func TestReviewFreeTextDecisionRequiresCompletedSessionAndValidInputs(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review authorization owner"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	input := ReviewDecision{Action: "reject", ItemRevision: item.Revision}
	before := domainState(t, s)
	var absent *Reviews
	if value, err := absent.Decide(t.Context(), token, "review-absent-service", "review", 1, input); !errors.Is(err, ErrDomainInput) || value != (Review{}) {
		t.Fatal("absent review service returned a result", value, err)
	}
	if value, err := reviews.Decide(nil, token, "review-nil-context", "review", 1, input); !errors.Is(err, ErrDomainInput) || value != (Review{}) {
		t.Fatal("nil context returned a result", value, err)
	}
	for _, attempt := range []struct {
		token, key, id string
		revision       int64
		input          ReviewDecision
		want           error
	}{
		{"", "review-no-session", "review", 1, input, ErrAuthentication},
		{token, "short", "review", 1, input, ErrDomainInput},
		{token, "review-no-id", "", 1, input, ErrDomainInput},
		{token, "review-no-revision", "review", 0, input, ErrPreconditionRequired},
		{token, "review-no-item-revision", "review", 1, ReviewDecision{Action: "reject"}, ErrPreconditionRequired},
		{token, "review-invalid-action", "review", 1, ReviewDecision{Action: "undo", ItemRevision: item.Revision}, ErrDomainInput},
	} {
		if value, err := reviews.Decide(t.Context(), attempt.token, attempt.key, attempt.id, attempt.revision, attempt.input); !errors.Is(err, attempt.want) || value != (Review{}) {
			t.Fatal("invalid review request returned a result", attempt.key, value, err)
		}
	}
	requireDomainState(t, s, before)
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	before = domainState(t, s)
	if value, err := reviews.Decide(t.Context(), token, "review-password-change", "review", 1, input); !errors.Is(err, ErrPasswordChangeRequired) || value != (Review{}) {
		t.Fatal("incomplete session approved a review", value, err)
	}
	requireDomainState(t, s, before)
}
