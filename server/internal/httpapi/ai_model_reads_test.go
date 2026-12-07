package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"homebox/internal/store"
)

func modelHTTPFixture(t *testing.T, extra int, corrupt bool) reviewHTTPFixture {
	t.Helper()
	return newReviewHTTPFixtureWithSeed(t, false, nil, func(tx *sql.Tx, _ string) error {
		ctx := t.Context()
		insert := `INSERT INTO ai_model_registry(model_key,model_id,revision,preprocess_version,dimension,sha256,active)
 VALUES(?,?,?,?,?,?,?)`
		for _, value := range []struct {
			key, id, revision, preprocessing string
			dimension, active                int
		}{
			{"a", "model-1", "revision-1", "preprocess-1", 1, 1},
			{"model/家\x00😀", "model\x00家", "revision/😀", "preprocess\x00家", 512, 1},
			{strings.Repeat("😀", 256), "model-3", "revision-3", "preprocess-3", 4096, 0},
		} {
			if _, err := tx.ExecContext(ctx, insert, value.key, value.id, value.revision, value.preprocessing, value.dimension, strings.Repeat("a", 64), value.active); err != nil {
				return err
			}
		}
		for i := 0; i < extra; i++ {
			if _, err := tx.ExecContext(ctx, insert, fmt.Sprintf("model-%04d", i), "model-extra", "revision", "preprocess", 512, strings.Repeat("b", 64), i%2); err != nil {
				return err
			}
		}
		if corrupt {
			_, err := tx.ExecContext(ctx, "UPDATE ai_model_registry SET sha256='PrivateInvalidDigest' WHERE model_key=?", "model/家\x00😀")
			return err
		}
		return nil
	})
}

type aiModelHTTPCollection struct {
	Data []store.AIModelSource `json:"data"`
}

func modelHTTPGet(f reviewHTTPFixture, path string) *httptest.ResponseRecorder {
	return respond(f.handler, domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", ""))
}

func modelHTTPCollection(t *testing.T, response *httptest.ResponseRecorder) aiModelHTTPCollection {
	t.Helper()
	var value aiModelHTTPCollection
	var fields map[string]json.RawMessage
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &value) != nil || json.Unmarshal(response.Body.Bytes(), &fields) != nil ||
		len(fields) != 1 || fields["data"] == nil || value.Data == nil || response.Header().Get("ETag") != "" ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("invalid model registry response: status %d", response.Code)
	}
	for _, invented := range []string{`"revision":`, `"manifest_version":`, `"assets":`, `"normalization":`, `"verified":`, `"path":`, "PrivateInvalidDigest"} {
		if strings.Contains(response.Body.String(), invented) {
			t.Fatal("registry response invented an artifact or proof", invented)
		}
	}
	return value
}

func TestAIModelsHTTPReturnsActualRegistryWithoutManifest(t *testing.T) {
	f := modelHTTPFixture(t, 0, false)
	response := modelHTTPGet(f, "/api/v1/ai/models")
	t.Logf("AI_MODELS_HTTP_CONTRACT %s", strings.TrimSpace(response.Body.String()))
	value := modelHTTPCollection(t, response)
	if len(value.Data) != 3 || value.Data[0].ModelKey != "a" || value.Data[0].Dimension != 1 || !value.Data[0].Active ||
		value.Data[1].ModelKey != "model/家\x00😀" || value.Data[1].ModelID != "model\x00家" || value.Data[1].ModelRevision != "revision/😀" ||
		value.Data[1].PreprocessVersion != "preprocess\x00家" || value.Data[1].Dimension != 512 || value.Data[1].SHA256 != strings.Repeat("a", 64) ||
		value.Data[2].ModelKey != strings.Repeat("😀", 256) || value.Data[2].Dimension != 4096 || value.Data[2].Active {
		t.Fatal("model registry lost exact metadata or binary ordering", value)
	}
	// The separate pinned-manifest route is not supplied by registry claims.
	expectError(t, modelHTTPGet(f, "/api/v1/ai/models/manifest"), 404, "NOT_FOUND")
}

func TestAIModelsHTTPReturnsExplicitEmptyRegistry(t *testing.T) {
	f := newReviewHTTPFixture(t, false)
	response := modelHTTPGet(f, "/api/v1/ai/models")
	t.Logf("AI_MODELS_HTTP_EMPTY_CONTRACT %s", strings.TrimSpace(response.Body.String()))
	value := modelHTTPCollection(t, response)
	if len(value.Data) != 0 {
		t.Fatal("an empty registry contained invented models", value)
	}
}

func TestAIModelsHTTPWithholdsOversizedOrCorruptRegistry(t *testing.T) {
	f := modelHTTPFixture(t, 497, false)
	if value := modelHTTPCollection(t, modelHTTPGet(f, "/api/v1/ai/models")); len(value.Data) != 500 {
		t.Fatal("500 valid models were not returned completely", len(value.Data))
	}
	for _, variant := range []struct {
		name    string
		extra   int
		corrupt bool
	}{{"overflow", 498, false}, {"corrupt", 0, true}} {
		t.Run(variant.name, func(t *testing.T) {
			f := modelHTTPFixture(t, variant.extra, variant.corrupt)
			response := modelHTTPGet(f, "/api/v1/ai/models")
			expectError(t, response, 503, "SERVICE_UNAVAILABLE")
			if strings.Contains(response.Body.String(), `"model_key"`) || strings.Contains(response.Body.String(), "PrivateInvalidDigest") {
				t.Fatal("an invalid registry exposed a prefix or private source")
			}
		})
	}
}

func TestAIModelsHTTPRejectsInvalidRequestsAndWorkerCredentials(t *testing.T) {
	f := modelHTTPFixture(t, 0, false)
	path := "/api/v1/ai/models"
	expectError(t, respond(f.handler, domainRequest(http.MethodGet, path, "", nil, "", "", "")), 401, "AUTHENTICATION_REQUIRED")
	worker := domainRequest(http.MethodGet, path, "", nil, "", "", "")
	worker.Header.Set("Authorization", "Bearer worker-fixture-token")
	expectError(t, respond(f.handler, worker), 401, "AUTHENTICATION_REQUIRED")
	request := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	request.Header.Del("Origin")
	modelHTTPCollection(t, respond(f.handler, request))
	for _, origin := range []string{"", "https://foreign.test"} {
		request := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		request.Header.Set("Origin", origin)
		expectError(t, respond(f.handler, request), 403, "ORIGIN_REJECTED")
	}
	request = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	expectError(t, respond(f.handler, request), 403, "ORIGIN_REJECTED")
	for _, method := range []string{http.MethodHead, http.MethodOptions, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		response := respond(f.handler, domainRequest(method, path, "", f.cookie, f.csrf, "model-http-method", `"1"`))
		expectError(t, response, 405, "METHOD_NOT_ALLOWED")
		if response.Header().Get("Allow") != http.MethodGet {
			t.Fatal("model registry advertised an unimplemented write")
		}
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = -1 },
		func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = 1 },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	} {
		request := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		mutate(request)
		expectError(t, respond(f.handler, request), 400, "INVALID_BODY")
	}
	for _, query := range []string{"key=x", "limit=1", "cursor=opaque", "%", strings.Repeat("x", (16<<10)+1)} {
		request := domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
		request.URL.RawQuery = query
		expectError(t, respond(f.handler, request), 400, "INVALID_QUERY")
	}
	request = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	request.URL.ForceQuery = true
	expectError(t, respond(f.handler, request), 400, "INVALID_QUERY")
	request = domainRequest(http.MethodGet, path, "", f.cookie, f.csrf, "", "")
	request.URL.RawPath = "/api/v1/ai/%6dodels"
	expectError(t, respond(f.handler, request), 400, "INVALID_QUERY")
}

func TestAIModelsHTTPRevalidatesSessionAfterBodyRead(t *testing.T) {
	f := modelHTTPFixture(t, 0, false)
	request := domainRequest(http.MethodGet, "/api/v1/ai/models", "", f.cookie, f.csrf, "", "")
	request.Body = io.NopCloser(&beforeRead{Reader: request.Body, before: func() {
		if _, err := f.auth.Logout(t.Context(), f.cookie.Value, "model-revoke-during-body"); err != nil {
			t.Fatal(err)
		}
	}})
	response := respond(f.handler, request)
	expectError(t, response, 401, "AUTHENTICATION_REQUIRED")
	if strings.Contains(response.Body.String(), `"model_key"`) {
		t.Fatal("revoked session received a model registry")
	}
}

func TestAIModelsHTTPRequiresCompletedSession(t *testing.T) {
	auth := newTestAuth(t)
	setupAccount(t, auth, false)
	cookie, csrf := testCredentials(t, auth, initialPassword)
	request := domainRequest(http.MethodGet, "/api/v1/ai/models", "", cookie, csrf, "", "")
	expectError(t, respond(authHandler(t, auth), request), 403, "PASSWORD_CHANGE_REQUIRED")
}

func TestAIModelsHTTPActualVerifiedTLSSocket(t *testing.T) {
	f := modelHTTPFixture(t, 0, false)
	server := httptest.NewUnstartedServer(nil)
	origin := "https://" + server.Listener.Addr().String()
	handler, err := New(Config{Auth: f.auth, PublicOrigin: origin, Assets: fstest.MapFS{"index.html": {Data: []byte("<main>App</main>")}}})
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.Config.Handler = handler
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 10 * time.Second
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/ai/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(f.cookie)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	var value aiModelHTTPCollection
	if err != nil || response.StatusCode != http.StatusOK || response.TLS == nil || len(response.TLS.VerifiedChains) == 0 ||
		response.Header.Get("Strict-Transport-Security") == "" || response.Header.Get("Cache-Control") != "no-store" ||
		response.Header.Get("ETag") != "" || json.Unmarshal(body, &value) != nil || len(value.Data) != 3 ||
		value.Data[1].ModelKey != "model/家\x00😀" || strings.Contains(string(body), `"manifest_version"`) {
		t.Fatal("verified TLS registry lost its source or transport protections", err)
	}
}
