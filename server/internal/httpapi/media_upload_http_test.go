package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"homebox/internal/password"
	"homebox/internal/store"
)

func managedUploadHandler(t *testing.T, auth *store.Auth, files *store.MediaFiles) http.Handler {
	t.Helper()
	handler, err := New(Config{Auth: auth, MediaFiles: files, MediaUploads: true, PublicOrigin: "https://homebox.test",
		Assets: fstest.MapFS{"index.html": {Data: []byte("fixture")}}})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func managedUploadRequest(t *testing.T, cookie *http.Cookie, csrf, key string, part uploadTestPart) *http.Request {
	t.Helper()
	body := uploadRequest(t, part)
	r := domainRequest(http.MethodPost, "/api/v1/media", "", cookie, csrf, key, "")
	r.Body, r.ContentLength = body.Body, body.ContentLength
	r.Header.Set("Content-Type", body.Header.Get("Content-Type"))
	return r
}

func TestMediaUploadHTTPAdmissionBeforeBody(t *testing.T) {
	_, auth, files, cookie, csrf, _ := recoveryHTTPFixture(t, true)
	handler := managedUploadHandler(t, auth, files)
	for _, tc := range []struct {
		field, value string
		status       int
		code         string
	}{
		{"Cookie", "", 401, "AUTHENTICATION_REQUIRED"},
		{"Origin", "https://other.invalid", 403, "ORIGIN_REJECTED"},
		{"X-CSRF-Token", "", 403, "CSRF_REJECTED"},
		{"X-HomeBox-Client-Version", "", 426, "CLIENT_UPGRADE_REQUIRED"},
		{"Idempotency-Key", "", 400, "INVALID_IDEMPOTENCY_KEY"},
		{"If-Match", `"1"`, 400, "INVALID_REVISION"},
		{"Content-Encoding", "gzip", 415, "UNSUPPORTED_MEDIA_TYPE"},
	} {
		r := domainRequest(http.MethodPost, "/api/v1/media", "", cookie, csrf, "admission-key", "")
		r.Header.Set(tc.field, tc.value)
		reader := &uploadCountingReader{}
		r.Body = io.NopCloser(reader)
		expectError(t, respond(handler, r), tc.status, tc.code)
		if reader.reads != 0 {
			t.Fatal("unexpected body read", tc.field)
		}
	}
	part := uploadPart("file", "private.webp", "image/webp", uploadWebPFixture(t))
	request := func() *http.Request { return managedUploadRequest(t, cookie, csrf, "admission-key", part) }
	r := request()
	r.URL.RawQuery = "owner=ignored"
	expectError(t, respond(handler, r), 400, "INVALID_MEDIA_URL")
	r = request()
	r.ContentLength = mediaUploadBodyLimit + 1
	expectError(t, respond(handler, r), 413, "BODY_TOO_LARGE")
	withImageSlot(uploadRecorder(), "busy", func() { expectError(t, respond(handler, request()), 503, "SERVICE_UNAVAILABLE") })
	_, other, _, otherCookie, otherCSRF, _ := recoveryHTTPFixture(t, false)
	expectError(t, respond(managedUploadHandler(t, other, files), managedUploadRequest(t, otherCookie, otherCSRF, "other-key", part)), 503, "SERVICE_UNAVAILABLE")
	pending := newTestAuth(t)
	setupAccount(t, pending, false)
	initial, token := testCredentials(t, pending, initialPassword)
	expectError(t, respond(managedUploadHandler(t, pending, files), managedUploadRequest(t, initial, token, "pending-key", part)), 403, "PASSWORD_CHANGE_REQUIRED")
}

func TestMediaUploadHTTPPublicationAndReplay(t *testing.T) {
	_, auth, files, cookie, csrf, _ := recoveryHTTPFixture(t, true)
	handler := managedUploadHandler(t, auth, files)
	file := uploadWebPFixture(t)
	send := func(name, key string, body []byte) *http.Request {
		return managedUploadRequest(t, cookie, csrf, key, uploadPart("file", name, "image/webp", body))
	}
	expectError(t, respond(handler, send("bad.webp", "invalid-key", []byte("not an image"))), 422, "VALIDATION_ERROR")
	reply := respond(handler, send("one.webp", "upload-key", file))
	var image store.Media
	if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &image) != nil || image.ID == "" || image.MIMEType != "image/png" || image.Verification != "verified" {
		t.Fatal("expected a sanitized PNG", reply.Code)
	}
	mediaHTTPResource(t, reply, image.ID, 1)
	for _, key := range []string{"upload-key", "deduplicate-key"} {
		if mediaHTTPResource(t, respond(handler, send("two.webp", key, file)), image.ID, 1) != image {
			t.Fatal("replay or deduplication changed the original")
		}
	}
	expectError(t, respond(handler, send("one.webp", "upload-key", file[:len(file)-1])), 409, "IDEMPOTENCY_CONFLICT")
	r := send("three.webp", "revoked-key", file)
	revoked := false
	r.Body = io.NopCloser(admissionProbeReader{r.Body, func() {
		if !revoked {
			revoked = true
			if _, err := auth.Logout(t.Context(), cookie.Value, "upload-logout-key"); err != nil {
				t.Fatal(err)
			}
		}
	}})
	expectError(t, respond(handler, r), 401, "AUTHENTICATION_REQUIRED")
	if !revoked {
		t.Fatal("expected session revocation during multipart read")
	}
}

func TestMediaUploadHTTPFrozenReceiptsAfterReopen(t *testing.T) {
	db, auth, files, cookie, csrf, path := recoveryHTTPFixture(t, true)
	handler := managedUploadHandler(t, auth, files)
	owner := catalogReply(t, respond(handler, domainRequest(http.MethodPost, "/api/v1/items", `{"name":"Fixture"}`, cookie, csrf, "retry-item-key", "")))
	part := uploadPart("file", "fixture.webp", "image/webp", uploadWebPFixture(t))
	upload := func() *http.Request {
		return managedUploadRequest(t, cookie, csrf, "retry-upload-key", part)
	}
	reply := respond(handler, upload())
	var receipt store.Media
	if json.Unmarshal(reply.Body.Bytes(), &receipt) != nil || receipt.ID == "" || receipt.Verification != "verified" {
		t.Fatal("expected a verified upload", reply.Code)
	}
	mediaHTTPResource(t, reply, receipt.ID, 1)
	links := "/api/v1/media/" + receipt.ID + "/links"
	body := fmt.Sprintf(`{"item_id":%q,"owner_revision":%d}`, owner.ID, owner.Revision)
	attach := func() store.MediaLink {
		t.Helper()
		r := domainRequest(http.MethodPost, links, body, cookie, csrf, "retry-link-key", `"1"`)
		response := respond(handler, r)
		var link store.MediaLink
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &link) != nil || link.ID == "" ||
			link.OwnerType != "item" || link.OwnerID != owner.ID || link.MediaID != receipt.ID || link.Revision != 1 {
			t.Fatal("unexpected attachment receipt", response.Code)
		}
		return link
	}
	link := attach()
	waitRecoveryHTTPPhase(t, files, "idle")
	if _, err := auth.Logout(t.Context(), cookie.Value, "retry-logout-key"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(t.Context(), store.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	auth, err = reopened.NewAuth(store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
	if err != nil {
		t.Fatal(err)
	}
	files, err = reopened.StartMediaFiles(t.Context(), auth)
	if err != nil {
		t.Fatal(err)
	}
	waitRecoveryHTTPPhase(t, files, "idle")
	handler = managedUploadHandler(t, auth, files)
	expectError(t, respond(handler, upload()), 401, "AUTHENTICATION_REQUIRED")
	cookie, csrf = testCredentials(t, auth, changedPassword)
	// The original proofs are stale for a new write, but valid for the exact receipts.
	if mediaHTTPResource(t, respond(handler, upload()), receipt.ID, 1) != receipt || attach() != link {
		t.Fatal("reopening changed a frozen receipt")
	}
	part.body = part.body[:len(part.body)-1]
	expectError(t, respond(handler, upload()), 409, "IDEMPOTENCY_CONFLICT")
	current := receipt
	current.Revision++
	page := globalMediaHTTPPage(t, respond(handler, domainRequest(http.MethodGet, "/api/v1/media", "", cookie, "", "", "")))
	if page.NextCursor != nil || len(page.Data) != 1 || page.Data[0] != current {
		t.Fatal("expected one current photo at the post-attachment revision")
	}
	membership := mediaHTTPPage(t, respond(handler, domainRequest(http.MethodGet, links, "", cookie, "", "", "")))
	if membership.NextCursor != nil || len(membership.Data) != 1 || membership.Data[0].MediaLink != link || membership.Data[0].Media != current {
		t.Fatal("replay changed the current photo membership")
	}
}

func TestMediaUploadHTTPBlockedRecoveryPreservesUnknownStage(t *testing.T) {
	db, auth, files, cookie, csrf, path := recoveryHTTPFixture(t, true)
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(path+".media", "staging", "unknown")
	if err := os.WriteFile(unknown, []byte("retain"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := db.StartMediaFiles(t.Context(), auth)
	if err != nil {
		t.Fatal(err)
	}
	waitRecoveryHTTPPhase(t, files, "blocked")
	r := managedUploadRequest(t, cookie, csrf, "blocked-key", uploadPart("file", "photo.webp", "image/webp", uploadWebPFixture(t)))
	reader := &uploadCountingReader{}
	r.Body = io.NopCloser(reader)
	expectError(t, respond(managedUploadHandler(t, auth, files), r), 503, "SERVICE_UNAVAILABLE")
	if data, err := os.ReadFile(unknown); err != nil || string(data) != "retain" || reader.reads != 0 {
		t.Fatal("blocked upload read a body or changed an unproven stage")
	}
}
