package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"homebox/internal/store"
)

func TestReviewHTTPCategorySelectionUsesExactPathAndOriginalProofs(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	taxonomy, err := store.NewTaxonomy(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := store.NewCatalog(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	root, err := taxonomy.CreateCategory(t.Context(), f.cookie.Value, "review-http-category-root", 0, store.CategoryCreate{Name: "Root"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := taxonomy.CreateCategory(t.Context(), f.cookie.Value, "review-http-category-leaf", root.Revision, store.CategoryCreate{Name: "Selected", ParentID: &root.ID})
	if err != nil {
		t.Fatal(err)
	}
	root, err = taxonomy.GetCategory(t.Context(), f.cookie.Value, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil {
		t.Fatal(err)
	}
	path := []store.ReviewCategoryProof{{ID: leaf.ID, Name: leaf.Name, Revision: leaf.Revision}, {ID: root.ID, Name: root.Name, Revision: root.Revision}}
	encode := func(value store.ReviewDecision) string {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	proof := store.ReviewDecision{Action: "accept", ItemRevision: item.Revision, CategoryPath: path}
	stale := proof
	stale.CategoryPath = append([]store.ReviewCategoryProof(nil), path...)
	stale.CategoryPath[1].Revision++
	expectError(t, reviewPatch(f, reviewListPath+"/category", encode(stale), "review-http-category-stale-parent", `"1"`), 409, "REVISION_CONFLICT")
	first := reviewPatch(f, reviewListPath+"/category", encode(proof), "review-http-category-apply", `"1"`)
	accepted := reviewDecisionReply(t, first, `"2"`)
	t.Logf("REVIEW_HTTP_CATEGORY_TARGET_CONTRACT %s", strings.TrimSpace(first.Body.String()))
	item, err = catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || item.CategoryID == nil || *item.CategoryID != leaf.ID || accepted.State != "accepted" || accepted.EffectiveValue == nil || *accepted.EffectiveValue != "PrivateCategory" {
		t.Fatal("HTTP category decision did not apply its explicit target", item, accepted, err)
	}
	leaf, err = taxonomy.GetCategory(t.Context(), f.cookie.Value, leaf.ID)
	if err != nil {
		t.Fatal(err)
	}
	root, err = taxonomy.GetCategory(t.Context(), f.cookie.Value, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	path = []store.ReviewCategoryProof{{ID: leaf.ID, Name: leaf.Name, Revision: leaf.Revision}, {ID: root.ID, Name: root.Name, Revision: root.Revision}}
	correctedName := leaf.Name
	correction := store.ReviewDecision{Action: "correct", ItemRevision: item.Revision, CorrectedValue: &correctedName, CategoryPath: path}
	response := reviewPatch(f, reviewListPath+"/category", encode(correction), "review-http-category-correct", `"2"`)
	corrected := reviewDecisionReply(t, response, `"3"`)
	t.Logf("REVIEW_HTTP_CATEGORY_TARGET_CONTRACT %s", strings.TrimSpace(response.Body.String()))
	if corrected.State != "corrected" || corrected.EffectiveValue == nil || *corrected.EffectiveValue != leaf.Name {
		t.Fatal("HTTP category correction did not use the selected target name", corrected)
	}
	latest, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || latest.Revision != item.Revision+1 || !reflect.DeepEqual(latest.ItemData, item.ItemData) {
		t.Fatal("equal category correction altered the selected Item", latest, err)
	}
	replay := reviewPatch(f, reviewListPath+"/category", encode(proof), "review-http-category-apply", `"1"`)
	if replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() || replay.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Fatal("HTTP category reconciliation did not return the frozen acknowledgement")
	}
}

func TestReviewHTTPCategoryPathBoundsAndExactText(t *testing.T) {
	path := make([]store.ReviewCategoryProof, store.MaxReviewCategoryPath)
	for index := range path {
		path[index] = store.ReviewCategoryProof{ID: fmt.Sprintf("category-%04d", index), Name: "Selected\x00家 ", Revision: 1}
	}
	encode := func(proofs []store.ReviewCategoryProof) string {
		t.Helper()
		body, err := json.Marshal(store.ReviewDecision{Action: "accept", ItemRevision: 1, CategoryPath: proofs})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	r := apiRequest(http.MethodPatch, reviewListPath+"/category", encode(path))
	r.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	value, ok := readReviewDecision(response, r, "request")
	if !ok || !reflect.DeepEqual(value.CategoryPath, path) {
		t.Fatal("maximum Category path or exact text did not survive parsing", response.Code)
	}
	tooMany := append(path, store.ReviewCategoryProof{ID: "overflow", Name: "Overflow", Revision: 1})
	r = apiRequest(http.MethodPatch, reviewListPath+"/category", encode(tooMany))
	r.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	if _, ok = readReviewDecision(response, r, "request"); ok {
		t.Fatal("oversized Category path was accepted")
	}
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), `"code":"VALIDATION_ERROR"`) {
		t.Fatal("oversized Category path returned an unexpected error", response.Code)
	}
	large := make([]store.ReviewCategoryProof, 200)
	for index := range large {
		large[index] = store.ReviewCategoryProof{ID: fmt.Sprintf("large-%03d", index), Name: strings.Repeat("😀", 200), Revision: 1}
	}
	r = apiRequest(http.MethodPatch, reviewListPath+"/category", encode(large))
	r.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	if _, ok = readReviewDecision(response, r, "request"); ok {
		t.Fatal("oversized serialized request was accepted")
	}
	if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"BODY_TOO_LARGE"`) {
		t.Fatal("oversized serialized request returned an unexpected error", response.Code)
	}
}

func TestReviewHTTPCategoryPathRejectsMalformedInput(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	path := reviewListPath + "/category"
	for index, test := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"action":"accept","item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":null}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[null]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","name":"N"}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","name":"N","revision":0}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","name":"N","revision":1.5}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","name":"N","revision":9007199254740992}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","name":"N","revision":1,"extra":1}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","id":"x","name":"N","revision":1}]}`, 400, "INVALID_JSON"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"c","name":"N","revision":1},{"id":"c","name":"N","revision":1}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"reject","item_revision":1,"category_path":[{"id":"c","name":"N","revision":1}]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"category_path":[{"id":"\ud800","name":"N","revision":1}]}`, 400, "INVALID_JSON"},
	} {
		response := reviewPatch(f, path, test.body, fmt.Sprintf("review-http-category-input-%d", index), `"1"`)
		expectError(t, response, test.status, test.code)
	}
}
