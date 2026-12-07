package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"homebox/internal/store"
)

func TestReviewHTTPTagSelectionUsesExactTargetAndOriginalProofs(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	taxonomy, err := store.NewTaxonomy(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := store.NewCatalog(f.auth)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := taxonomy.CreateTag(t.Context(), f.cookie.Value, "review-http-tag-target", "Selected")
	if err != nil {
		t.Fatal(err)
	}
	item, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil {
		t.Fatal(err)
	}
	proof := store.ReviewTagProof{ID: tag.ID, Name: tag.Name, Revision: tag.Revision}
	encode := func(value store.ReviewDecision) string {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	originalProof := proof
	input := store.ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &originalProof}
	stale := proof
	stale.Revision++
	expectError(t, reviewPatch(f, reviewListPath+"/tag", encode(store.ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &stale}), "review-http-tag-stale-target", `"1"`), 409, "REVISION_CONFLICT")
	first := reviewPatch(f, reviewListPath+"/tag", encode(input), "review-http-tag-apply", `"1"`)
	accepted := reviewDecisionReply(t, first, `"2"`)
	t.Logf("REVIEW_HTTP_TAG_TARGET_CONTRACT %s", strings.TrimSpace(first.Body.String()))
	current, err := catalog.Get(t.Context(), f.cookie.Value, f.other)
	if err != nil || current.Revision != item.Revision+1 || !reflect.DeepEqual(current.ItemData, item.ItemData) || accepted.State != "accepted" ||
		accepted.EffectiveValue == nil || *accepted.EffectiveValue != "PrivateTag" {
		t.Fatal("HTTP Tag decision did not preserve the Item and accepted value", current, accepted, err)
	}
	page, err := catalog.PageTags(t.Context(), f.cookie.Value, f.other, "", 50)
	if err != nil || len(page.Data) != 1 || page.Data[0].ID != tag.ID || page.Data[0].Revision != proof.Revision+1 {
		t.Fatal("HTTP decision did not assign the explicitly selected Tag", page, err)
	}
	tag = page.Data[0]
	proof = store.ReviewTagProof{ID: tag.ID, Name: tag.Name, Revision: tag.Revision}
	correction := tag.Name
	response := reviewPatch(f, reviewListPath+"/tag", encode(store.ReviewDecision{Action: "correct", ItemRevision: current.Revision, CorrectedValue: &correction, TagTarget: &proof}), "review-http-tag-correct", `"2"`)
	corrected := reviewDecisionReply(t, response, `"3"`)
	t.Logf("REVIEW_HTTP_TAG_TARGET_CONTRACT %s", strings.TrimSpace(response.Body.String()))
	if corrected.State != "corrected" || corrected.EffectiveValue == nil || *corrected.EffectiveValue != tag.Name {
		t.Fatal("HTTP Tag correction did not preserve the selected name", corrected)
	}
	replay := reviewPatch(f, reviewListPath+"/tag", encode(input), "review-http-tag-apply", `"1"`)
	if replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() || replay.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Fatal("HTTP Tag reconciliation did not return the original acknowledgement")
	}
}

func TestReviewHTTPTagTargetRejectsMalformedInput(t *testing.T) {
	f := newReviewHTTPFixture(t, false, 0, 1)
	path := reviewListPath + "/tag"
	for index, test := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"action":"accept","item_revision":1}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":null}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":[]}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","name":"N"}}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","name":"N","revision":0}}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","name":"N","revision":1.5}}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","name":"N","revision":9007199254740992}}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","name":"N","revision":1,"extra":true}}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","id":"x","name":"N","revision":1}}`, 400, "INVALID_JSON"},
		{`{"action":"reject","item_revision":1,"tag_target":{"id":"t","name":"N","revision":1}}`, 422, "VALIDATION_ERROR"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"\ud800","name":"N","revision":1}}`, 400, "INVALID_JSON"},
		{`{"action":"accept","item_revision":1,"tag_target":{"id":"t","name":"N","revision":1},"category_path":[{"id":"c","name":"C","revision":1}]}`, 422, "VALIDATION_ERROR"},
	} {
		response := reviewPatch(f, path, test.body, fmt.Sprintf("review-http-tag-input-%d", index), `"1"`)
		expectError(t, response, test.status, test.code)
	}
}
