package store

import (
	"errors"
	"math"
	"testing"
)

func TestReviewDecisionRejectsCorruptFrozenResult(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review frozen response"})
	seedSyncReviewSource(t, s, item.ID, "review", "keyword", "needs_review", "approved", nil, nil, nil, nil)
	input := ReviewDecision{Action: "accept", ItemRevision: item.Revision}
	if value, err := reviews.Decide(t.Context(), token, "review-corrupt-frozen", "review", 1, input); err != nil || value.State != "accepted" {
		t.Fatal("initial review failed", value, err)
	}
	// An operator with unrestricted SQL/schema access can rewrite both private
	// copies; the result validator must still reject inconsistent effective text.
	execSQL(t, s.db, "DROP TRIGGER mutation_events_no_update")
	execSQL(t, s.db, `UPDATE mutation_events SET result_json=json_set(result_json,'$.effective_value','different')
 WHERE operation='patch_ai_reviews_id'`)
	execSQL(t, s.db, `UPDATE api_idempotency SET response_json=(SELECT result_json FROM mutation_events WHERE operation='patch_ai_reviews_id')
 WHERE operation='patch_ai_reviews_id'`)
	before := domainState(t, s)
	if value, err := reviews.Decide(t.Context(), token, "review-corrupt-frozen", "review", 1, input); !errors.Is(err, ErrDomainState) || value != (Review{}) {
		t.Fatal("inconsistent frozen review returned as success", value, err)
	}
	requireDomainState(t, s, before)
}

func TestReviewDecisionResultValidation(t *testing.T) {
	base := Review{ID: "review", Revision: 1, ItemID: "item", FieldKey: "keyword", RawValue: "raw", State: "accepted",
		EffectiveValue: testPointer("raw"), ReviewedAt: testPointer("2026-11-27T00:00:00Z")}
	if err := base.validateDomainResult(); err != nil {
		t.Fatal("valid accepted review failed validation", err)
	}
	for _, invalid := range []struct {
		name   string
		change func(*Review)
	}{
		{"id", func(v *Review) { v.ID = "" }},
		{"item", func(v *Review) { v.ItemID = "" }},
		{"revision", func(v *Review) { v.Revision = 0 }},
		{"unsafe revision", func(v *Review) { v.Revision = maxSafeInteger + 1 }},
		{"field", func(v *Review) { v.FieldKey = "" }},
		{"raw", func(v *Review) { v.RawValue = "\xff" }},
		{"correction", func(v *Review) { v.CorrectedValue = testPointer("\xff") }},
		{"media", func(v *Review) { v.MediaID = testPointer("") }},
		{"job", func(v *Review) { v.SourceJobID = testPointer("") }},
		{"model", func(v *Review) { v.ModelID = testPointer("") }},
		{"instant", func(v *Review) { v.ReviewedAt = testPointer("invalid") }},
		{"confidence NaN", func(v *Review) { v.Confidence = testPointer(math.NaN()) }},
		{"confidence infinity", func(v *Review) { v.Confidence = testPointer(math.Inf(1)) }},
		{"confidence negative", func(v *Review) { v.Confidence = testPointer(-0.1) }},
		{"confidence above one", func(v *Review) { v.Confidence = testPointer(1.1) }},
		{"pending effective", func(v *Review) { v.State = "needs_review" }},
		{"rejected effective", func(v *Review) { v.State = "rejected" }},
		{"rejected instant", func(v *Review) { v.State, v.EffectiveValue, v.ReviewedAt = "rejected", nil, nil }},
		{"accepted instant", func(v *Review) { v.ReviewedAt = nil }},
		{"accepted effective missing", func(v *Review) { v.EffectiveValue = nil }},
		{"accepted effective mismatch", func(v *Review) { v.EffectiveValue = testPointer("other") }},
		{"corrected missing", func(v *Review) { v.State, v.CorrectedValue = "corrected", nil }},
		{"corrected effective missing", func(v *Review) { v.State, v.CorrectedValue, v.EffectiveValue = "corrected", testPointer("other"), nil }},
		{"corrected effective mismatch", func(v *Review) { v.State, v.CorrectedValue = "corrected", testPointer("other") }},
		{"unknown state", func(v *Review) { v.State = "other" }},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			value := base
			invalid.change(&value)
			if err := value.validateDomainResult(); !errors.Is(err, ErrDomainState) {
				t.Fatal("invalid review result was accepted", value, err)
			}
		})
	}
	pending := base
	pending.State, pending.EffectiveValue, pending.ReviewedAt = "needs_review", nil, nil
	rejected := pending
	rejected.State, rejected.ReviewedAt = "rejected", testPointer("2026-11-27T00:00:00Z")
	corrected := base
	corrected.State, corrected.CorrectedValue, corrected.EffectiveValue = "corrected", testPointer("edited"), testPointer("edited")
	for _, value := range []Review{pending, rejected, corrected} {
		if err := value.validateDomainResult(); err != nil {
			t.Fatal("valid review state was rejected", value.State, err)
		}
	}
}
