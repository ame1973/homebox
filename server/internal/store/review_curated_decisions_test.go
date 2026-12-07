package store

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestReviewCuratedDecisionsApplyOnlyTheExplicitField(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	inventory, err := NewInventory(auth)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"title", "brand", "model"} {
		t.Run(field, func(t *testing.T) {
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "OriginalName", Brand: testPointer("OriginalBrand"), Model: testPointer("OriginalModel")})
			unit, err := inventory.CreateUnit(t.Context(), token, "review-curated-unit-"+field, item.ID, item.Revision, UnitCreate{})
			if err != nil {
				t.Fatal(err)
			}
			item = getCatalogItem(t, catalog, token, item.ID)
			raw := "Candidate" + field + "Zqx"
			id := "review-curated-" + field
			seedSyncReviewSource(t, s, item.ID, id, field, "needs_review", raw, nil, nil, nil, nil)
			for _, scope := range []struct{ kind, id string }{{"item", item.ID}, {"unit", unit.ID}} {
				if strings.Contains(projectedSearchText(t, s, scope.kind, scope.id), raw) {
					t.Fatal("unreviewed curated suggestion entered search", field, scope)
				}
			}
			for _, table := range []string{"search_fts", "unit_search_fts"} {
				if scalar[int](t, s.db, "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", raw) != 0 {
					t.Fatal("unreviewed curated suggestion entered FTS", field, table)
				}
			}
			input := ReviewDecision{Action: "accept", ItemRevision: item.Revision}
			accepted, err := reviews.Decide(t.Context(), token, "review-curated-accept-"+field, id, 1, input)
			if err != nil || accepted.Revision != 2 || accepted.State != "accepted" || accepted.EffectiveValue == nil || *accepted.EffectiveValue != raw {
				t.Fatal("explicit acceptance did not retain the actual candidate", accepted, err)
			}
			want := item.ItemData
			switch field {
			case "title":
				want.Name = raw
			case "brand":
				want.Brand = &raw
			case "model":
				want.Model = &raw
			}
			current := getCatalogItem(t, catalog, token, item.ID)
			if current.Revision != item.Revision+1 || !reflect.DeepEqual(current.ItemData, want) {
				t.Fatal("acceptance did not apply exactly the selected field", field, current, want)
			}
			for _, scope := range []struct{ kind, id string }{{"item", item.ID}, {"unit", unit.ID}} {
				if !strings.Contains(projectedSearchText(t, s, scope.kind, scope.id), raw) {
					t.Fatal("accepted curated value did not reach current search", field, scope)
				}
			}
			for _, table := range []string{"search_fts", "unit_search_fts"} {
				if scalar[int](t, s.db, "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", raw) != 1 {
					t.Fatal("accepted curated value did not reach FTS", field, table)
				}
			}
			manual := "Manual" + field + "Zqx"
			patch := ItemPatch{}
			switch field {
			case "title":
				patch.Name = &manual
			case "brand":
				patch.Brand = NullableString{Set: true, Value: &manual}
			case "model":
				patch.Model = NullableString{Set: true, Value: &manual}
			}
			current, err = catalog.Patch(t.Context(), token, "review-manual-override-"+field, item.ID, current.Revision, patch)
			if err != nil {
				t.Fatal(err)
			}
			for _, scope := range []struct{ kind, id string }{{"item", item.ID}, {"unit", unit.ID}} {
				text := projectedSearchText(t, s, scope.kind, scope.id)
				if strings.Contains(text, raw) || !strings.Contains(text, manual) {
					t.Fatal("old accepted candidate overrode current curated source", field, scope, text)
				}
			}
			for _, table := range []string{"search_fts", "unit_search_fts"} {
				if scalar[int](t, s.db, "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", raw) != 0 ||
					scalar[int](t, s.db, "SELECT COUNT(*) FROM "+table+" WHERE "+table+" MATCH ?", manual) != 1 {
					t.Fatal("FTS did not follow the manual override", field, table)
				}
			}
			rejected, err := reviews.Decide(t.Context(), token, "review-curated-reject-"+field, id, accepted.Revision,
				ReviewDecision{Action: "reject", ItemRevision: current.Revision})
			if err != nil || rejected.State != "rejected" || rejected.EffectiveValue != nil {
				t.Fatal("explicit rejection failed", rejected, err)
			}
			after := getCatalogItem(t, catalog, token, item.ID)
			if after.Revision != current.Revision+1 || !reflect.DeepEqual(after.ItemData, current.ItemData) {
				t.Fatal("rejection changed separately curated Item fields", field, current, after)
			}
			if replay, err := reviews.Decide(t.Context(), token, "review-curated-accept-"+field, id, 1, input); err != nil || !reflect.DeepEqual(replay, accepted) {
				t.Fatal("original-key replay adopted the later Item", replay, err)
			}
		})
	}
}

func TestReviewCuratedCorrectionPreservesExactValuesAndBounds(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	for _, field := range []string{"title", "brand", "model"} {
		t.Run(field, func(t *testing.T) {
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Original"})
			id := "review-correct-" + field
			seedSyncReviewSource(t, s, item.ID, id, field, "needs_review", "Unapproved", nil, nil, nil, nil)
			value := " \x00家é " + strings.Repeat("😀", 294)
			result, err := reviews.Decide(t.Context(), token, "review-curated-correct-"+field, id, 1,
				ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &value})
			if err != nil || result.State != "corrected" || result.EffectiveValue == nil || *result.EffectiveValue != value || result.RawValue != "Unapproved" {
				t.Fatal("curated correction was not retained exactly", result, err)
			}
			current := getCatalogItem(t, catalog, token, item.ID)
			switch field {
			case "title":
				if current.Name != value {
					t.Fatal("title correction changed", current.Name)
				}
			case "brand":
				if current.Brand == nil || *current.Brand != value {
					t.Fatal("brand correction changed", current.Brand)
				}
			case "model":
				if current.Model == nil || *current.Model != value {
					t.Fatal("model correction changed", current.Model)
				}
			}
		})
	}
	for _, invalid := range []struct{ name, field, raw string }{
		{"empty title", "title", ""}, {"long title", "title", strings.Repeat("😀", 301)},
		{"long brand", "brand", strings.Repeat("😀", 301)}, {"long model", "model", strings.Repeat("😀", 301)},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Original"})
			id := "invalid-" + invalid.field + "-" + item.ID
			seedSyncReviewSource(t, s, item.ID, id, invalid.field, "needs_review", invalid.raw, nil, nil, nil, nil)
			before := domainState(t, s)
			if value, err := reviews.Decide(t.Context(), token, "review-invalid-curated-"+item.ID, id, 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision}); !errors.Is(err, ErrDomainInput) || value != (Review{}) {
				t.Fatal("invalid curated source was applied", value, err)
			}
			requireDomainState(t, s, before)
			long := strings.Repeat("😀", 301)
			if result, err := reviews.Decide(t.Context(), token, "review-long-correction-"+item.ID, id, 1,
				ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &long}); !errors.Is(err, ErrDomainInput) || result != (Review{}) {
				t.Fatal("overlong curated correction was applied", result, err)
			}
			requireDomainState(t, s, before)
			if _, err := reviews.Decide(t.Context(), token, "review-reject-invalid-"+item.ID, id, 1,
				ReviewDecision{Action: "reject", ItemRevision: item.Revision}); err != nil {
				t.Fatal("invalid suggestion could not be rejected without applying it", err)
			}
		})
	}
}

func TestReviewCuratedEmptyBrandAndModelAreNotNull(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	for _, field := range []string{"brand", "model"} {
		t.Run(field, func(t *testing.T) {
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Original"})
			id := "empty-" + field
			seedSyncReviewSource(t, s, item.ID, id, field, "needs_review", "", nil, nil, nil, nil)
			result, err := reviews.Decide(t.Context(), token, "review-empty-"+field, id, 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision})
			if err != nil || result.EffectiveValue == nil || *result.EffectiveValue != "" {
				t.Fatal("valid empty curated value was rejected", result, err)
			}
			current := getCatalogItem(t, catalog, token, item.ID)
			actual := current.Brand
			if field == "model" {
				actual = current.Model
			}
			if actual == nil || *actual != "" {
				t.Fatal("empty curated value was silently converted to null", field, actual)
			}
		})
	}
}

func TestReviewCuratedSameValueRecordsDecisionWithoutRewritingField(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Existing title"})
	seedSyncReviewSource(t, s, item.ID, "review", "title", "needs_review", item.Name, nil, nil, nil, nil)
	execSQL(t, s.db, "CREATE TRIGGER guard_same_review_field BEFORE UPDATE OF name ON items BEGIN SELECT RAISE(FAIL,'unnecessary field write'); END")
	value, err := reviews.Decide(t.Context(), token, "review-existing-title", "review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision})
	if err != nil || value.Revision != 2 || value.State != "accepted" {
		t.Fatal("equal-value decision did not record a review", value, err)
	}
	after := getCatalogItem(t, catalog, token, item.ID)
	if after.Revision != item.Revision+1 || !reflect.DeepEqual(after.ItemData, item.ItemData) {
		t.Fatal("equal-value review changed the Item fields or missed its revision", after)
	}
}

func TestReviewCuratedDecisionRejectsTriggeredSourceDamage(t *testing.T) {
	for _, damage := range []struct{ name, statement string }{
		{"other item field", "UPDATE items SET model='Unexpected' WHERE id=NEW.id"},
		{"review raw", "UPDATE ai_review_entries SET raw_value='Unexpected' WHERE id='review'"},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, _, _, token := reviewFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Original"})
			seedSyncReviewSource(t, s, item.ID, "review", "title", "needs_review", "Proposed", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER damage_review_curated AFTER UPDATE OF name ON items BEGIN "+damage.statement+"; END")
			before := domainState(t, s)
			if value, err := reviews.Decide(t.Context(), token, "review-curated-trigger-damage", "review", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision}); !errors.Is(err, ErrDomainState) || value != (Review{}) {
				t.Fatal("triggered damage returned a successful decision", damage.name, value, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewCuratedDecisionsRejectIgnoredWritesAndCompetingItemProofs(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Original"})
	seedSyncReviewSource(t, s, item.ID, "first-review", "title", "needs_review", "CandidateTitle", nil, nil, nil, nil)
	seedSyncReviewSource(t, s, item.ID, "second-review", "brand", "needs_review", "CandidateBrand", nil, nil, nil, nil)
	execSQL(t, s.db, "CREATE TRIGGER ignore_review_curated BEFORE UPDATE OF name,brand,model ON items BEGIN SELECT RAISE(IGNORE); END")
	before := domainState(t, s)
	if value, err := reviews.Decide(t.Context(), token, "review-curated-ignore", "first-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision}); !errors.Is(err, ErrDomainState) || value != (Review{}) {
		t.Fatal("ignored curated write returned success", value, err)
	}
	requireDomainState(t, s, before)
	execSQL(t, s.db, "DROP TRIGGER ignore_review_curated")
	type outcome struct {
		value Review
		err   error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, id := range []string{"first-review", "second-review"} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			value, err := reviews.Decide(t.Context(), token, "review-competing-"+id, id, 1, ReviewDecision{Action: "accept", ItemRevision: item.Revision})
			results <- outcome{value, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	applied, conflicted := 0, 0
	for result := range results {
		switch {
		case result.err == nil && result.value.Revision == 2:
			applied++
		case errors.Is(result.err, ErrRevisionConflict) && result.value == (Review{}):
			conflicted++
		default:
			t.Fatal("competing Item proofs were not serialized", result)
		}
	}
	if applied != 1 || conflicted != 1 {
		t.Fatal("both competing curated suggestions were applied", applied, conflicted)
	}
}
