//go:build linux

package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"homebox/internal/password"
	"homebox/internal/store"
)

// Exercise the internal handoff only in the disposable private fixture.
// A status-only handler must not enable uploads just because it has a worker.
func stageLinkedWebP(t *testing.T, handler http.Handler, files *store.MediaFiles, cookie *http.Cookie, csrf string) (store.Media, store.MediaLink) {
	t.Helper()
	owner := catalogReply(t, respond(handler, domainRequest(http.MethodPost, "/api/v1/items", `{"name":"Fixture"}`, cookie, csrf, "content-item-key", "")))
	key := "synthetic-webp-key"
	part := uploadPart("file", "private-input.webp", "image/WebP", uploadWebPFixture(t))
	multipart := uploadRequest(t, part)
	request := domainRequest(http.MethodPost, "/api/v1/media", "", cookie, csrf, key, "")
	request.Body, request.ContentLength = multipart.Body, multipart.ContentLength
	request.Header.Set("Content-Type", multipart.Header.Get("Content-Type"))
	expectError(t, respond(handler, request), http.StatusNotFound, "NOT_FOUND")

	upload := func(input uploadTestPart) (store.Media, error) {
		t.Helper()
		r := uploadRequest(t, input)
		var result store.Media
		var err error
		processed := false
		processMediaUpload(uploadRecorder(), r, "request", func(file []byte, mime string) {
			if mime != "image/webp" || !bytes.Equal(file, input.body) {
				t.Fatal("WebP multipart body was not preserved")
			}
			processed = true
			result, err = files.Upload(r.Context(), cookie.Value, key, mime, file)
		})
		if !processed {
			t.Fatal("valid multipart request was not admitted")
		}
		return result, err
	}
	media, err := upload(part)
	if err != nil || media.ID == "" || media.Revision != 1 || media.Verification != "verified" || media.MIMEType != "image/png" || media.Width != 2 || media.Height != 3 {
		t.Fatal("managed WebP ingestion did not publish a verified PNG", err)
	}
	links := "/api/v1/media/" + media.ID + "/links"
	empty := mediaHTTPPage(t, respond(handler, domainRequest(http.MethodGet, links, "", cookie, "", "", "")))
	if len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("publication implicitly attached the image")
	}
	body := fmt.Sprintf(`{"item_id":%q,"owner_revision":%d}`, owner.ID, owner.Revision)
	attach := func() store.MediaLink {
		t.Helper()
		reply := respond(handler, domainRequest(http.MethodPost, links, body, cookie, csrf, "content-link-key", `"1"`))
		var link store.MediaLink
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &link) != nil || link.ID == "" || link.Revision != 1 ||
			link.MediaID != media.ID || link.OwnerType != "item" || link.OwnerID != owner.ID {
			t.Fatal("unexpected attachment response", reply.Code)
		}
		return link
	}
	link := attach()
	if replay, err := upload(part); err != nil || replay != media {
		t.Fatal("upload did not replay its frozen response", err)
	}
	if attach() != link {
		t.Fatal("attachment replay changed the link")
	}
	part.body = part.body[:len(part.body)-1]
	if _, err := upload(part); !errors.Is(err, store.ErrIdempotencyConflict) {
		t.Fatal("changed input reused an upload key", err)
	}
	return media, link
}

type contentProbeWriter struct {
	http.ResponseWriter
	probe func()
}

func (w contentProbeWriter) Write(p []byte) (int, error) {
	w.probe()
	return w.ResponseWriter.Write(p)
}

func TestMediaContentThroughTLSAfterReopen(t *testing.T) {
	db, initialAuth, files, cookie, csrf, path := recoveryHTTPFixture(t, true)
	published, link := stageLinkedWebP(t, recoveryHTTPHandler(t, initialAuth, files), files, cookie, csrf)
	var input bytes.Buffer
	if err := png.Encode(&input, image.NewNRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	media, err := files.Upload(t.Context(), cookie.Value, "synthetic-content-key", "image/png", input.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	waitRecoveryHTTPPhase(t, files, "idle")
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen as serve does, without starting the upload or recovery worker.
	current, err := store.Open(t.Context(), store.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	auth, err := current.NewAuth(store.AuthConfig{PasswordParams: password.Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	origin := "https://" + server.Listener.Addr().String()
	server.Config.Handler, err = New(Config{Auth: auth, PublicOrigin: origin, Assets: fstest.MapFS{"index.html": {Data: []byte("<main>fixture</main>")}}})
	if err != nil {
		t.Fatal(err)
	}
	server.StartTLS()
	client := server.Client()
	client.Timeout = 5 * time.Second
	read := func(media store.Media, suffix string, status int) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/api/v1/media/"+media.ID+"/content"+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		r.AddCookie(cookie)
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		h := response.Header
		if err != nil || response.StatusCode != status || h.Get("Cache-Control") != "no-store" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Set-Cookie") != "" {
			t.Fatal("unexpected protected response", response.StatusCode, err)
		}
		if status != 200 {
			if h.Get("ETag") != "" || h.Get("Content-Type") != "application/json; charset=utf-8" || bytes.Contains(raw, []byte(media.SHA256)) || bytes.Contains(raw, []byte(path)) || bytes.Contains(raw, []byte("PNG")) {
				t.Fatal("failure exposed private content")
			}
			return
		}
		hash := sha256.Sum256(raw)
		if h.Get("ETag") != strconv.Quote(strconv.FormatInt(media.Revision, 10)) || h.Get("Content-Type") != "image/png" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" || response.ContentLength != media.Bytes || hex.EncodeToString(hash[:]) != media.SHA256 {
			t.Fatal("original did not match the verified resource")
		}
		decoded, err := png.Decode(bytes.NewReader(raw))
		if err != nil || int64(decoded.Bounds().Dx()) != media.Width || int64(decoded.Bounds().Dy()) != media.Height {
			t.Fatal("stored image did not decode at its declared dimensions")
		}
	}
	ownerPath := "/api/v1/media/links?owner_type=item&owner_id=" + link.OwnerID
	page := mediaHTTPPage(t, respond(recoveryHTTPHandler(t, auth, nil), domainRequest(http.MethodGet, ownerPath, "", cookie, "", "", "")))
	published.Revision++ // Only the separate attachment advances membership.
	if page.NextCursor != nil || len(page.Data) != 1 || page.Data[0].MediaLink != link || page.Data[0].Media != published {
		t.Fatal("reopened Item did not retain exactly one reviewed link")
	}
	read(page.Data[0].Media, "", 200)
	get := func(suffix string, status int) { read(media, suffix, status) }
	get("", 200)
	get("?id=other", 400)
	// Exercise both directions without sleeps or a deliberately slow client.
	response := httptest.NewRecorder()
	probed := false
	writer := contentProbeWriter{response, func() {
		probed = true
		expectUploadBusy(t)
	}}
	request := domainRequest(http.MethodGet, "/api/v1/media/"+media.ID+"/content", "", cookie, "", "", "")
	recoveryHTTPHandler(t, auth, nil).ServeHTTP(writer, request)
	if !probed || response.Code != http.StatusOK {
		t.Fatal("original delivery did not reach the response writer")
	}
	processed := false
	processMediaUpload(uploadRecorder(), uploadStreamRequest(1, 0), "request", func([]byte, string) {
		processed = true
		get("", 503)
	})
	if !processed {
		t.Fatal("multipart consumer did not run")
	}
	get("", 200)
	objects := filepath.Join(path+".media", "objects")
	file := filepath.Join(objects, "sha256-"+media.SHA256)
	alias := filepath.Join(objects, "alias")
	if err := os.Link(file, alias); err != nil {
		t.Fatal(err)
	}
	get("", 503)
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, alias); err != nil {
		t.Fatal(err)
	}
	get("", 503)
	if err := os.Symlink(alias, file); err != nil {
		t.Fatal(err)
	}
	get("", 503)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, make([]byte, media.Bytes), 0o400); err != nil {
		t.Fatal(err)
	}
	get("", 503)
	if err := os.Rename(alias, file); err != nil {
		t.Fatal(err)
	}
	get("", 200)
	if err := os.Rename(filepath.Join(objects, ".homebox-owner"), filepath.Join(objects, "missing-marker")); err != nil {
		t.Fatal(err)
	}
	get("", 503)
	if _, err := os.Lstat(filepath.Join(objects, ".homebox-owner")); !os.IsNotExist(err) {
		t.Fatal("read recreated a private marker")
	}
	if _, err = auth.Logout(t.Context(), cookie.Value, "fixture-content-logout"); err != nil {
		t.Fatal(err)
	}
	get("", 401)
}
