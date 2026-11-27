package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func reviewFixture(t *testing.T) (*Store, *Catalog, *Reviews, *Auth, *time.Time, string) {
	t.Helper()
	s, auth, now, _, token := completedAuthFixture(t)
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	reviews, err := NewReviews(auth)
	if err != nil {
		t.Fatal(err)
	}
	return s, catalog, reviews, auth, now, token
}

func TestReviewPagesExposeActualCandidatesOnlyToCompletedSessions(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	first := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review owner"})
	second := createCatalogItem(t, catalog, token, ItemCreate{Name: "Another owner"})
	reviewed := "2026-11-27T11:12:13Z"
	seedSyncReviewSource(t, s, first.ID, "review-a", "keyword", "needs_review", "PrivatePendingOCR", nil, nil, nil, nil)
	seedSyncReviewSource(t, s, first.ID, "review-b", "specification", "corrected", "SupersededRaw", testPointer("Reviewed value"), &reviewed, nil, testPointer("Reviewed value"))
	seedSyncReviewSource(t, s, second.ID, "review-c", "keyword", "rejected", "PrivateRejectedOCR", nil, &reviewed, nil, nil)
	execSQL(t, s.db, `INSERT INTO ai_jobs(id,kind,item_id,status,available_at,model_id,created_at,updated_at)
 VALUES('review-source-job','ocr',?,'completed','2026','model-1','2026','2026')`, first.ID)
	execSQL(t, s.db, "UPDATE ai_review_entries SET source_job_id='review-source-job',model_id='model-1',confidence=0.75 WHERE id='review-a'")
	before := domainState(t, s)
	page, err := reviews.Page(t.Context(), token, "", 2, ReviewFilters{})
	if err != nil || len(page.Data) != 2 || page.NextCursor == nil {
		t.Fatal("initial review page was not complete", page, err)
	}
	pending, corrected := page.Data[0], page.Data[1]
	if pending.ID != "review-a" || pending.ItemID != first.ID || pending.Revision != 1 || pending.State != "needs_review" ||
		pending.FieldKey != "keyword" || pending.RawValue != "PrivatePendingOCR" || pending.EffectiveValue != nil ||
		pending.CorrectedValue != nil || pending.MediaID != nil || pending.ReviewedAt != nil ||
		pending.SourceJobID == nil || *pending.SourceJobID != "review-source-job" || pending.ModelID == nil || *pending.ModelID != "model-1" ||
		pending.Confidence == nil || *pending.Confidence != 0.75 {
		t.Fatal("pending candidate did not retain exact authorized source", pending)
	}
	if corrected.ID != "review-b" || corrected.RawValue != "SupersededRaw" || corrected.CorrectedValue == nil ||
		*corrected.CorrectedValue != "Reviewed value" || corrected.EffectiveValue == nil || *corrected.EffectiveValue != "Reviewed value" ||
		corrected.ReviewedAt == nil || *corrected.ReviewedAt != reviewed {
		t.Fatal("corrected candidate lost its distinct raw and effective values", corrected)
	}
	last, err := reviews.Page(t.Context(), token, *page.NextCursor, 2, ReviewFilters{})
	if err != nil || len(last.Data) != 1 || last.NextCursor != nil || last.Data[0].ID != "review-c" || last.Data[0].EffectiveValue != nil {
		t.Fatal("review continuation lost or approved the rejected candidate", last, err)
	}
	filtered, err := reviews.Page(t.Context(), token, "", 20, ReviewFilters{State: "needs_review", ItemID: first.ID})
	if err != nil || len(filtered.Data) != 1 || !reflect.DeepEqual(filtered.Data[0], pending) || filtered.NextCursor != nil {
		t.Fatal("review filters did not select the actual source", filtered, err)
	}
	after := domainState(t, s)
	for _, table := range []string{"ai_review_entries", "search_documents", "unit_search_documents", "current_projections", "sync_changes", "projection_revisions", "mutation_events"} {
		if before[table] != after[table] {
			t.Fatal("review read changed source, search or projections", table)
		}
	}
	projection := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='ai_review' AND entity_id='review-a'")
	if strings.Contains(projection, "PrivatePendingOCR") || scalar[int](t, s.db, "SELECT COUNT(*) FROM search_documents WHERE reviewed_ai LIKE '%PrivatePendingOCR%'") != 0 {
		t.Fatal("review reading published unreviewed OCR")
	}
	if result, err := reviews.Page(t.Context(), "", "", 10, ReviewFilters{}); !errors.Is(err, ErrAuthentication) || result.Data != nil {
		t.Fatal("unauthenticated review read returned private source", result, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	if result, err := reviews.Page(t.Context(), token, "", 10, ReviewFilters{}); !errors.Is(err, ErrPasswordChangeRequired) || result.Data != nil {
		t.Fatal("incomplete session returned private source", result, err)
	}
}

func TestReviewPagesReadSourceWithoutProjectionRepair(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review source owner"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "PrivateCandidate", nil, nil, nil, nil)
	for _, damage := range []struct{ name, statement string }{
		{"missing", "DELETE FROM current_projections WHERE entity_type='ai_review' AND entity_id='review'"},
		{"poisoned", "INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) VALUES('ai_review','review',1,'{}','2026')"},
	} {
		t.Run(damage.name, func(t *testing.T) {
			execSQL(t, s.db, damage.statement)
			before := domainState(t, s)
			page, err := reviews.Page(t.Context(), token, "", 10, ReviewFilters{})
			if err != nil || len(page.Data) != 1 || page.Data[0].RawValue != "PrivateCandidate" ||
				page.Data[0].State != "needs_review" || page.Data[0].EffectiveValue != nil {
				t.Fatal("review source was replaced by a cached projection", page, err)
			}
			after := domainState(t, s)
			for _, table := range []string{"ai_review_entries", "current_projections", "sync_changes", "search_documents"} {
				if before[table] != after[table] {
					t.Fatal("review read repaired a projection or changed source", table)
				}
			}
		})
	}
}

func TestReviewPagesBindFiltersLimitSessionAndExpiry(t *testing.T) {
	s, catalog, reviews, auth, now, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Cursor owner"})
	other := createCatalogItem(t, catalog, token, ItemCreate{Name: "Different owner"})
	for _, id := range []string{"a", "b", "c"} {
		seedSyncReviewSource(t, s, item.ID, id, "keyword", "needs_review", "private", nil, nil, nil, nil)
	}
	filters := ReviewFilters{State: "needs_review", ItemID: item.ID}
	first, err := reviews.Page(t.Context(), token, "", 1, filters)
	if err != nil || first.NextCursor == nil {
		t.Fatal("review cursor missing", err)
	}
	for _, value := range []struct {
		filters ReviewFilters
		limit   int
	}{
		{ReviewFilters{State: "rejected", ItemID: item.ID}, 1},
		{ReviewFilters{State: "needs_review", ItemID: other.ID}, 1},
		{filters, 2},
	} {
		page, err := reviews.Page(t.Context(), token, *first.NextCursor, value.limit, value.filters)
		if !errors.Is(err, ErrInvalidCursor) || page.Data != nil || page.NextCursor != nil {
			t.Fatal("cursor was accepted for a different review scope", page, err)
		}
	}
	_, fresh := login(t, auth)
	continued, err := reviews.Page(t.Context(), fresh, *first.NextCursor, 1, filters)
	if err != nil || len(continued.Data) != 1 || continued.Data[0].ID != "b" {
		t.Fatal("same-principal fresh session could not continue", continued, err)
	}
	*now = now.Add(metadataCursorLifetime)
	if page, err := reviews.Page(t.Context(), fresh, *first.NextCursor, 1, filters); !errors.Is(err, ErrInvalidCursor) || page.Data != nil {
		t.Fatal("expired review cursor returned source", page, err)
	}
}

func TestReviewPagesWithholdCorruptSourceAndLookahead(t *testing.T) {
	for _, failure := range []struct{ name, statement string }{
		{"raw unicode", "UPDATE ai_review_entries SET raw_value=CAST(X'ff' AS TEXT) WHERE id='b'"},
		{"corrected unicode", "UPDATE ai_review_entries SET corrected_value=CAST(X'ff' AS TEXT) WHERE id='b'"},
		{"oversized raw", "UPDATE ai_review_entries SET raw_value=printf('%.*c',10001,'x') WHERE id='b'"},
		{"invalid timestamp", "UPDATE ai_review_entries SET state='rejected',reviewed_at='not-an-instant' WHERE id='b'"},
		{"oversized model", "UPDATE ai_review_entries SET model_id=printf('%.*c',129,'x') WHERE id='b'"},
		{"missing revision", "DELETE FROM current_projections WHERE entity_type='ai_review' AND entity_id='b'; DELETE FROM projection_revisions WHERE entity_type='ai_review' AND entity_id='b'"},
		{"invalid owner", "UPDATE items SET name=CAST(X'ff' AS TEXT)"},
		{"missing job", "PRAGMA foreign_keys=OFF; UPDATE ai_review_entries SET source_job_id='missing-job' WHERE id='b'; PRAGMA foreign_keys=ON"},
		{"invalid confidence", "PRAGMA ignore_check_constraints=ON; UPDATE ai_review_entries SET confidence=2 WHERE id='b'; PRAGMA ignore_check_constraints=OFF"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Corrupt review owner"})
			for _, id := range []string{"a", "b"} {
				seedSyncReviewSource(t, s, item.ID, id, "keyword", "needs_review", "private", nil, nil, nil, nil)
			}
			execSQL(t, s.db, failure.statement)
			before := domainState(t, s)
			page, err := reviews.Page(t.Context(), token, "", 1, ReviewFilters{})
			if !errors.Is(err, ErrDomainState) || page.Data != nil || page.NextCursor != nil {
				t.Fatal("corrupt lookahead returned a review prefix", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewPagesPreserveExactIDsAndRejectInvalidFirstIdentity(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Exact review identities"})
	ids := []string{strings.Repeat("\x00", 128), "a\x00家", strings.Repeat("😀", 128), "\U0010ffff"}
	for _, id := range ids {
		seedSyncReviewSource(t, s, item.ID, id, "keyword", "needs_review", "private", nil, nil, nil, nil)
	}
	cursor := ""
	for index, id := range ids {
		page, err := reviews.Page(t.Context(), token, cursor, 1, ReviewFilters{})
		if err != nil || len(page.Data) != 1 || page.Data[0].ID != id || (page.NextCursor == nil) != (index == len(ids)-1) {
			t.Fatal("continuation changed or skipped an exact review identity", index, page, err)
		}
		if page.NextCursor != nil {
			cursor = *page.NextCursor
		}
	}
	seedSyncReviewSource(t, s, item.ID, "", "keyword", "needs_review", "private", nil, nil, nil, nil)
	before := domainState(t, s)
	if page, err := reviews.Page(t.Context(), token, "", 1, ReviewFilters{}); !errors.Is(err, ErrDomainState) || page.Data != nil {
		t.Fatal("invalid empty first identity was skipped", page, err)
	}
	requireDomainState(t, s, before)
}

func TestReviewPagesRejectInvalidInputAndLateSessionRevocation(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review authorization"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "private", nil, nil, nil, nil)
	for _, input := range []struct {
		limit   int
		filters ReviewFilters
	}{
		{0, ReviewFilters{}}, {101, ReviewFilters{}}, {1, ReviewFilters{State: "unknown"}},
		{1, ReviewFilters{ItemID: strings.Repeat("x", 129)}},
	} {
		if page, err := reviews.Page(t.Context(), token, "", input.limit, input.filters); !errors.Is(err, ErrDomainInput) || page.Data != nil {
			t.Fatal("invalid review input was accepted", page, err)
		}
	}
	if value, err := NewReviews(nil); !errors.Is(err, ErrDomainInput) || value != nil {
		t.Fatal("reviews service accepted an absent authenticator", value, err)
	}
	var missing *Reviews
	if page, err := missing.Page(t.Context(), token, "", 1, ReviewFilters{}); !errors.Is(err, ErrDomainInput) || page.Data != nil {
		t.Fatal("absent reviews service returned private data", page, err)
	}
	if page, err := reviews.Page(nil, token, "", 1, ReviewFilters{}); !errors.Is(err, ErrDomainInput) || page.Data != nil {
		t.Fatal("nil review context returned private data", page, err)
	}
	if page, err := reviews.Page(t.Context(), token, strings.Repeat("x", 2049), 1, ReviewFilters{}); !errors.Is(err, ErrDomainInput) || page.Data != nil {
		t.Fatal("oversized review cursor was accepted", page, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := reviews.Page(ctx, token, "", 1, ReviewFilters{}); !errors.Is(err, context.Canceled) || page.Data != nil {
		t.Fatal("canceled review read returned private data", page, err)
	}
	execSQL(t, s.db, `CREATE TRIGGER revoke_review_session AFTER UPDATE OF last_seen_at ON sessions BEGIN
 UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id; END`)
	before := domainState(t, s)
	if page, err := reviews.Page(t.Context(), token, "", 1, ReviewFilters{}); !errors.Is(err, ErrAuthentication) || page.Data != nil {
		t.Fatal("revoked session received private review data", page, err)
	}
	requireDomainState(t, s, before)
}
