//go:build linux

package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

func TestMediaContentThroughTLSAfterReopen(t *testing.T) {
	db, _, files, cookie, _, path := recoveryHTTPFixture(t, true)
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
	get := func(suffix string, status int) {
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
	}
	get("", 200)
	get("?id=other", 400)
	func() {
		originalSlot <- struct{}{}
		defer func() { <-originalSlot }()
		get("", 503)
	}()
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
