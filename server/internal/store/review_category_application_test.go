package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func reviewedCategoryPath(t *testing.T, taxonomy *Taxonomy, token string, ids ...string) []ReviewCategoryProof {
	t.Helper()
	proof := make([]ReviewCategoryProof, 0, len(ids))
	for _, id := range ids {
		category, err := taxonomy.GetCategory(t.Context(), token, id)
		if err != nil {
			t.Fatal(err)
		}
		proof = append(proof, ReviewCategoryProof{ID: category.ID, Name: category.Name, Revision: category.Revision})
	}
	return proof
}

func TestReviewCategoryAppliesExplicitReviewedTarget(t *testing.T) {
	for _, action := range []string{"accept", "correct"} {
		t.Run(action, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "SharedRoot", nil)
			old := createCategory(t, taxonomy, token, "OriginalCategory", &root.ID)
			target := createCategory(t, taxonomy, token, "SelectedCategory", &root.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review owner", CategoryID: &old.ID})
			inventory, err := NewInventory(auth)
			if err != nil {
				t.Fatal(err)
			}
			unit, err := inventory.CreateUnit(t.Context(), token, "category-review-unit", item.ID, item.Revision, UnitCreate{})
			if err != nil {
				t.Fatal(err)
			}
			item = getCatalogItem(t, catalog, token, item.ID)
			oldBefore := reviewedCategoryPath(t, taxonomy, token, old.ID, root.ID)
			selected := reviewedCategoryPath(t, taxonomy, token, target.ID, root.ID)
			seedSyncReviewSource(t, s, item.ID, "category-review", "category", "needs_review", "PrivateCategorySuggestion", nil, nil, nil, nil)
			input := ReviewDecision{Action: action, ItemRevision: item.Revision, CategoryPath: selected}
			if action == "correct" {
				input.CorrectedValue = testPointer(target.Name)
			}
			result, err := reviews.Decide(t.Context(), token, "category-apply-reviewed", "category-review", 1, input)
			if err != nil || result.Revision != 2 || result.State != map[string]string{"accept": "accepted", "correct": "corrected"}[action] || result.EffectiveValue == nil {
				t.Fatal("explicit category decision failed", result, err)
			}
			wantEffective := "PrivateCategorySuggestion"
			if action == "correct" {
				wantEffective = target.Name
			}
			if *result.EffectiveValue != wantEffective {
				t.Fatal("review lost its explicitly selected effective value", result)
			}
			after := getCatalogItem(t, catalog, token, item.ID)
			if after.CategoryID == nil || *after.CategoryID != target.ID || after.Revision != item.Revision+1 {
				t.Fatal("review did not apply the explicitly selected category", after)
			}
			for _, proof := range []ReviewCategoryProof{oldBefore[0], selected[0], selected[1]} {
				actual := reviewedCategoryPath(t, taxonomy, token, proof.ID)[0]
				if actual.Revision != proof.Revision+1 || actual.Name != proof.Name {
					t.Fatal("affected category aggregate was not advanced once", proof, actual)
				}
			}
			for _, scope := range []struct{ kind, id string }{{"item", item.ID}, {"unit", unit.ID}} {
				text := projectedSearchText(t, s, scope.kind, scope.id)
				if !strings.Contains(text, target.Name) || strings.Contains(text, old.Name) || strings.Contains(text, "PrivateCategorySuggestion") {
					t.Fatal("search did not derive from the current selected category", scope.kind, text)
				}
			}
			var audit struct {
				PreviousCategoryID *string             `json:"previous_category_id"`
				Category           ReviewCategoryProof `json:"category"`
			}
			note := scalar[string](t, s.db, "SELECT note FROM mutation_events WHERE operation='patch_ai_reviews_id'")
			if json.Unmarshal([]byte(note), &audit) != nil || audit.PreviousCategoryID == nil || *audit.PreviousCategoryID != old.ID || audit.Category != selected[0] {
				t.Fatal("audit did not retain the explicitly reviewed classification target", note)
			}
			updated, err := catalog.Patch(t.Context(), token, "category-apply-manual-override", item.ID, after.Revision,
				ItemPatch{CategoryID: NullableID{Set: true, Value: &old.ID}})
			if err != nil {
				t.Fatal(err)
			}
			latestTarget := reviewedCategoryPath(t, taxonomy, token, target.ID)[0]
			if _, err = taxonomy.DeleteCategory(t.Context(), token, "category-remove-original-target", target.ID, latestTarget.Revision); err != nil {
				t.Fatal(err)
			}
			replay, err := reviews.Decide(t.Context(), token, "category-apply-reviewed", "category-review", 1, input)
			if err != nil || !reflect.DeepEqual(replay, result) {
				t.Fatal("original-key reconciliation did not preserve the frozen decision", replay, err)
			}
			current := getCatalogItem(t, catalog, token, item.ID)
			if !reflect.DeepEqual(current, updated) || current.CategoryID == nil || *current.CategoryID != old.ID {
				t.Fatal("reconciliation reapplied a superseded classification", current)
			}
		})
	}
}

func TestReviewCategorySelectsExactIdentityWhenLabelsMatch(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	root := createCategory(t, taxonomy, token, "Root", nil)
	old := createCategory(t, taxonomy, token, "Same label", &root.ID)
	currentRoot, err := taxonomy.GetCategory(t.Context(), token, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	target, err := taxonomy.CreateCategory(t.Context(), token, "create-distinct-same-label", currentRoot.Revision,
		CategoryCreate{Name: "Same label", ParentID: &root.ID})
	if err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Ambiguous category owner", CategoryID: &old.ID})
	before := projectedSearchText(t, s, "item", item.ID)
	path := reviewedCategoryPath(t, taxonomy, token, target.ID, root.ID)
	seedSyncReviewSource(t, s, item.ID, "ambiguous-category-review", "category", "needs_review", "Same label", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "category-explicit-identity", "ambiguous-category-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
	if err != nil || result.State != "accepted" {
		t.Fatal("explicit Category identity was not accepted", result, err)
	}
	actual := getCatalogItem(t, catalog, token, item.ID)
	if actual.CategoryID == nil || *actual.CategoryID != target.ID || projectedSearchText(t, s, "item", item.ID) != before {
		t.Fatal("the decision inferred the Category from an ambiguous label", actual)
	}
}

func TestReviewCategoryKeepsEqualAssignmentWithoutTouchingClassification(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	root := createCategory(t, taxonomy, token, "Root", nil)
	leaf := createCategory(t, taxonomy, token, "Current", &root.ID)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Equal category owner", CategoryID: &leaf.ID})
	path := reviewedCategoryPath(t, taxonomy, token, leaf.ID, root.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", root.ID)
	seedSyncReviewSource(t, s, item.ID, "equal-category-review", "category", "needs_review", "private", nil, nil, nil, nil)
	count := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='category'")
	result, err := reviews.Decide(t.Context(), token, "category-review-equal", "equal-category-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
	if err != nil || result.State != "accepted" {
		t.Fatal("explicit equal-category decision failed", result, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='category'") != count ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='category' AND entity_id=?", root.ID) != 0 ||
		!reflect.DeepEqual(reviewedCategoryPath(t, taxonomy, token, leaf.ID, root.ID), path) {
		t.Fatal("equal assignment changed category authority or repaired an ancestor")
	}
}

func TestReviewCategoryRejectsUnexpectedPathAndOversizedProof(t *testing.T) {
	for _, field := range []string{"keyword", "tag", "category"} {
		t.Run(field, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			category := createCategory(t, taxonomy, token, "Target", nil)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Unexpected proof owner"})
			seedSyncReviewSource(t, s, item.ID, "unexpected-category-proof", field, "needs_review", "private", nil, nil, nil, nil)
			path := reviewedCategoryPath(t, taxonomy, token, category.ID)
			before := domainState(t, s)
			input := ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path}
			if field == "category" {
				input.Action = "reject"
			}
			if result, err := reviews.Decide(t.Context(), token, "category-unexpected-proof", "unexpected-category-proof", 1, input); !errors.Is(err, ErrDomainInput) || result != (Review{}) {
				t.Fatal("a category proof was accepted for the wrong intent", result, err)
			}
			requireDomainState(t, s, before)
		})
	}
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Too many proofs"})
	seedSyncReviewSource(t, s, item.ID, "oversized-category-proof", "category", "needs_review", "private", nil, nil, nil, nil)
	path := make([]ReviewCategoryProof, MaxReviewCategoryPath+1)
	before := domainState(t, s)
	result, err := reviews.Decide(t.Context(), token, "category-oversized-proof", "oversized-category-proof", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
	if !errors.Is(err, ErrDomainInput) || result != (Review{}) {
		t.Fatal("oversized category proof returned success", result, err)
	}
	requireDomainState(t, s, before)
}

func TestReviewCategoryRollsBackLateClassificationDamage(t *testing.T) {
	for _, damage := range []struct {
		name, timing string
		statement    func(Category, Category, Category) string
	}{
		{"old source", "AFTER UPDATE OF last_seen_at ON sessions", func(old, _, _ Category) string {
			return fmt.Sprintf("UPDATE categories SET name='LateOld' WHERE id='%s'", old.ID)
		}},
		{"target source", "AFTER UPDATE OF last_seen_at ON sessions", func(_, target, _ Category) string {
			return fmt.Sprintf("UPDATE categories SET name='LateTarget' WHERE id='%s'", target.ID)
		}},
		{"ancestor current bytes", "AFTER UPDATE OF last_seen_at ON sessions", func(_, _, root Category) string {
			return fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='category' AND entity_id='%s'", root.ID)
		}},
		{"target current removed", "AFTER UPDATE OF last_seen_at ON sessions", func(_, target, _ Category) string {
			return fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='category' AND entity_id='%s'", target.ID)
		}},
		{"target frozen removed", "AFTER UPDATE OF last_seen_at ON sessions", func(_, target, _ Category) string {
			return fmt.Sprintf("DELETE FROM sync_changes WHERE entity_type='category' AND entity_id='%s' AND entity_revision=(SELECT revision FROM projection_revisions WHERE entity_type='category' AND entity_id='%s')", target.ID, target.ID)
		}},
		{"target frozen duplicated", "AFTER UPDATE OF last_seen_at ON sessions", func(_, target, _ Category) string {
			return fmt.Sprintf(`INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 SELECT entity_type,entity_id,operation,entity_revision,projection_json,created_at FROM sync_changes
 WHERE entity_type='category' AND entity_id='%s' AND entity_revision=(SELECT revision FROM projection_revisions WHERE entity_type='category' AND entity_id='%s')`, target.ID, target.ID)
		}},
		{"ignored item write", "BEFORE UPDATE OF category_id ON items", func(_, _, _ Category) string {
			return "SELECT RAISE(IGNORE)"
		}},
		{"ignored category current", "BEFORE INSERT ON current_projections WHEN NEW.entity_type='category'", func(_, _, _ Category) string {
			return "SELECT RAISE(IGNORE)"
		}},
	} {
		t.Run(damage.name, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Root", nil)
			old := createCategory(t, taxonomy, token, "Old", &root.ID)
			target := createCategory(t, taxonomy, token, "Target", &root.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Late damage owner", CategoryID: &old.ID})
			path := reviewedCategoryPath(t, taxonomy, token, target.ID, root.ID)
			seedSyncReviewSource(t, s, item.ID, "category-damage", "category", "needs_review", "private", nil, nil, nil, nil)
			execSQL(t, s.db, "CREATE TRIGGER category_review_damage "+damage.timing+" BEGIN "+damage.statement(old, target, root)+"; END")
			before := domainState(t, s)
			proofs := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs")
			result, err := reviews.Decide(t.Context(), token, "category-review-damage", "category-damage", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
			want := error(ErrDomainState)
			if damage.name == "target current removed" {
				want = errSyncTaxonomyUncovered
			}
			if !errors.Is(err, want) || result != (Review{}) {
				t.Fatal("classification decision committed late damage", damage.name, result, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs") != proofs {
				t.Fatal("failed classification decision retained a search proof")
			}
		})
	}
}

func TestReviewCategoryAppliesDeepProofWithoutOversizingAuditNote(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Deep classification owner"})
	var parent *string
	var path []ReviewCategoryProof
	for index := 0; index < 105; index++ {
		id := fmt.Sprintf("legacy-deep-category-%03d", index)
		name := fmt.Sprintf("Depth-%03d-%s", index, strings.Repeat("x", 150))
		execSQL(t, s.db, "INSERT INTO categories(id,parent_id,name) VALUES(?,?,?)", id, parent, name)
		execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('category',?,1)", id)
		if index == 104 {
			payload, err := json.Marshal(CategoryData{ID: id, ParentID: parent, Name: name})
			if err != nil {
				t.Fatal(err)
			}
			execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('category',?,1,?,'2026')`, id, string(payload))
		}
		path = append(path, ReviewCategoryProof{ID: id, Name: name, Revision: 1})
		parent = &id
	}
	slices.Reverse(path)
	encoded, err := json.Marshal(path)
	if err != nil || len(encoded) <= 10000 {
		t.Fatal("fixture did not exceed the audit-note limit", err)
	}
	seedSyncReviewSource(t, s, item.ID, "deep-category-review", "category", "needs_review", "private", nil, nil, nil, nil)
	result, err := reviews.Decide(t.Context(), token, "deep-category-apply", "deep-category-review", 1,
		ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
	if err != nil || result.State != "accepted" {
		t.Fatal("valid deep Category proof failed", result, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='category'") != len(path) {
		t.Fatal("category mutation did not publish every changed ancestor")
	}
	note := scalar[string](t, s.db, "SELECT note FROM mutation_events WHERE operation='patch_ai_reviews_id'")
	var audit struct {
		PreviousCategoryID *string             `json:"previous_category_id"`
		Category           ReviewCategoryProof `json:"category"`
	}
	if len(note) > 10000 || json.Unmarshal([]byte(note), &audit) != nil || audit.PreviousCategoryID != nil || audit.Category != path[0] {
		t.Fatal("audit did not retain the bounded selected leaf proof", len(note))
	}
}

func TestReviewCategoryPreservesExactLegacyTargetText(t *testing.T) {
	s, catalog, reviews, _, _, token := reviewFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Exact category owner"})
	id := "\x00/家" + strings.Repeat("😀", 125)
	name := "Selected\x00家 &"
	data := CategoryData{ID: id, Name: name}
	payload, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "INSERT INTO categories(id,parent_id,name) VALUES(?,NULL,?)", id, name)
	execSQL(t, s.db, "INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('category',?,1)", id)
	execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('category',?,1,?,'2026')`, id, string(payload))
	seedSyncReviewSource(t, s, item.ID, "exact-category-review", "category", "needs_review", "private", nil, nil, nil, nil)
	proof := []ReviewCategoryProof{{ID: id, Name: name, Revision: 1}}
	result, err := reviews.Decide(t.Context(), token, "category-exact-legacy-target", "exact-category-review", 1,
		ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &name, CategoryPath: proof})
	if err != nil || result.State != "corrected" || result.EffectiveValue == nil || *result.EffectiveValue != name {
		t.Fatal("valid legacy target text was changed", result, err)
	}
	actual := getCatalogItem(t, catalog, token, item.ID)
	if actual.CategoryID == nil || *actual.CategoryID != id || !strings.Contains(projectedSearchText(t, s, "item", item.ID), name) {
		t.Fatal("exact Category ID or name was lost")
	}
	var audit struct {
		PreviousCategoryID *string             `json:"previous_category_id"`
		Category           ReviewCategoryProof `json:"category"`
	}
	note := scalar[string](t, s.db, "SELECT note FROM mutation_events WHERE operation='patch_ai_reviews_id'")
	if json.Unmarshal([]byte(note), &audit) != nil || audit.Category != proof[0] {
		t.Fatal("audit did not preserve the exact legacy target")
	}
}

func TestReviewCategorySnapshotsPathBeforeFingerprint(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	category := createCategory(t, taxonomy, token, "Original category", nil)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Snapshot owner"})
	seedSyncReviewSource(t, s, item.ID, "category-snapshot", "category", "needs_review", "private", nil, nil, nil, nil)
	path := reviewedCategoryPath(t, taxonomy, token, category.ID)
	original := slices.Clone(path)
	input := ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path}
	clock := auth.now
	auth.now = func() time.Time {
		path[0].ID = "other"
		path[0].Name = "Changed"
		path[0].Revision++
		return clock()
	}
	value, err := reviews.Decide(t.Context(), token, "category-original-proof", "category-snapshot", 1, input)
	auth.now = clock
	if err != nil || value.State != "accepted" {
		t.Fatal("caller-owned path changed the category decision", value, err)
	}
	current := getCatalogItem(t, catalog, token, item.ID)
	if current.CategoryID == nil || *current.CategoryID != category.ID {
		t.Fatal("caller-owned path changed the selected Category", current)
	}
	input.CategoryPath = original
	if replay, err := reviews.Decide(t.Context(), token, "category-original-proof", "category-snapshot", 1, input); err != nil || !reflect.DeepEqual(replay, value) {
		t.Fatal("the original selected path could not be reconciled", replay, err)
	}
}

func TestReviewCategorySerializesCompetingTargets(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	root := createCategory(t, taxonomy, token, "Shared", nil)
	first := createCategory(t, taxonomy, token, "First", &root.ID)
	second := createCategory(t, taxonomy, token, "Second", &root.ID)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Concurrent category owner"})
	seedSyncReviewSource(t, s, item.ID, "category-concurrent", "category", "needs_review", "private", nil, nil, nil, nil)
	paths := [][]ReviewCategoryProof{reviewedCategoryPath(t, taxonomy, token, first.ID, root.ID), reviewedCategoryPath(t, taxonomy, token, second.ID, root.ID)}
	type outcome struct {
		value Review
		err   error
	}
	results := make(chan outcome, len(paths))
	start := make(chan struct{})
	var workers sync.WaitGroup
	for index, path := range paths {
		workers.Add(1)
		go func(index int, path []ReviewCategoryProof) {
			defer workers.Done()
			<-start
			value, err := reviews.Decide(t.Context(), token, fmt.Sprintf("category-concurrent-%d", index), "category-concurrent", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
			results <- outcome{value, err}
		}(index, path)
	}
	close(start)
	workers.Wait()
	close(results)
	accepted, conflicts := 0, 0
	for result := range results {
		switch {
		case result.err == nil && result.value.Revision == 2:
			accepted++
		case errors.Is(result.err, ErrRevisionConflict) && result.value == (Review{}):
			conflicts++
		default:
			t.Fatal("competing category reviews returned an unexpected result", result)
		}
	}
	if accepted != 1 || conflicts != 1 || scalar[int](t, s.db, "SELECT COUNT(*) FROM mutation_events WHERE operation='patch_ai_reviews_id'") != 1 {
		t.Fatal("competing category decisions did not commit exactly once")
	}
}

func TestReviewCategoryRejectsDamagedTargetAuthority(t *testing.T) {
	for _, damage := range []string{"missing current", "invalid current", "missing counter", "cycle", "missing source"} {
		t.Run(damage, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Root", nil)
			leaf := createCategory(t, taxonomy, token, "Target", &root.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Damaged target owner"})
			path := reviewedCategoryPath(t, taxonomy, token, leaf.ID, root.ID)
			seedSyncReviewSource(t, s, item.ID, "damaged-category-target", "category", "needs_review", "private", nil, nil, nil, nil)
			switch damage {
			case "missing current":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", leaf.ID)
			case "invalid current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='category' AND entity_id=?", leaf.ID)
			case "missing counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", leaf.ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='category' AND entity_id=?", leaf.ID)
			case "cycle":
				execSQL(t, s.db, "UPDATE categories SET parent_id=? WHERE id=?", leaf.ID, root.ID)
			case "missing source":
				execSQL(t, s.db, "DELETE FROM categories WHERE id=?", leaf.ID)
			}
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "category-damaged-target", "damaged-category-target", 1,
				ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path})
			if err == nil || result != (Review{}) {
				t.Fatal("damaged target returned a Category decision", damage, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestReviewCategoryRequiresExactSelectedPath(t *testing.T) {
	for _, failure := range []string{"missing", "empty", "leaf revision", "parent revision", "leaf name", "parent name", "missing parent", "extra parent", "wrong order", "duplicate", "correction mismatch"} {
		t.Run(failure, func(t *testing.T) {
			s, catalog, reviews, auth, _, token := reviewFixture(t)
			taxonomy, err := NewTaxonomy(auth)
			if err != nil {
				t.Fatal(err)
			}
			root := createCategory(t, taxonomy, token, "Root", nil)
			leaf := createCategory(t, taxonomy, token, "Leaf", &root.ID)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Category proof owner"})
			seedSyncReviewSource(t, s, item.ID, "category-proof", "category", "needs_review", "private", nil, nil, nil, nil)
			path := reviewedCategoryPath(t, taxonomy, token, leaf.ID, root.ID)
			input := ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path}
			want := error(ErrRevisionConflict)
			switch failure {
			case "missing":
				input.CategoryPath, want = nil, ErrDomainInput
			case "empty":
				input.CategoryPath, want = []ReviewCategoryProof{}, ErrDomainInput
			case "leaf revision":
				input.CategoryPath[0].Revision++
			case "parent revision":
				input.CategoryPath[1].Revision++
			case "leaf name":
				input.CategoryPath[0].Name = "Different"
			case "parent name":
				input.CategoryPath[1].Name = "Different"
			case "missing parent":
				input.CategoryPath = input.CategoryPath[:1]
			case "extra parent":
				input.CategoryPath = append(input.CategoryPath, ReviewCategoryProof{ID: "unknown", Name: "Unknown", Revision: 1})
			case "wrong order":
				input.CategoryPath[0], input.CategoryPath[1] = input.CategoryPath[1], input.CategoryPath[0]
			case "duplicate":
				input.CategoryPath = append(input.CategoryPath, input.CategoryPath[0])
				want = ErrDomainInput
			case "correction mismatch":
				input.Action, input.CorrectedValue, want = "correct", testPointer("not the selected category"), ErrDomainInput
			}
			before := domainState(t, s)
			result, err := reviews.Decide(t.Context(), token, "category-invalid-proof", "category-proof", 1, input)
			if !errors.Is(err, want) || result != (Review{}) {
				t.Fatal("invalid selected category proof returned success", failure, result, err)
			}
			requireDomainState(t, s, before)
		})
	}
}
