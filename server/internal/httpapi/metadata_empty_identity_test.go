//go:build linux

package httpapi

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMetadataHTTPFirstPagesWithholdEmptyIdentities(t *testing.T) {
	db, auth, _, cookie, csrf, path := recoveryHTTPFixture(t, false)
	handler := recoveryHTTPHandler(t, auth, nil)
	// Keep this test-only descriptor open until after SQLite's owning Store
	// closes; closing another descriptor earlier can drop process-scoped locks.
	raw, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout%285000%29"}).String())
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)
	conn, err := raw.Conn(t.Context())
	if err != nil {
		_ = db.Close()
		_ = raw.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	})
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for index, id := range []string{"", "\x00valid", "z"} {
		names := []string{"Private invalid", "Private first", "Private last"}
		codes := []string{"EMPTY", "NUL", "LAST"}
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO locations(id,code,name,created_at,updated_at) VALUES(?,?,?,'2026','2026')`, []any{id, codes[index], names[index]}},
			{`INSERT INTO categories(id,parent_id,name) VALUES(?,NULL,?)`, []any{id, names[index]}},
			{`INSERT INTO tags(id,name) VALUES(?,?)`, []any{id, names[index]}},
		} {
			if _, err = tx.ExecContext(t.Context(), statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
		for _, kind := range []string{"location", "category", "tag"} {
			if _, err = tx.ExecContext(t.Context(), `INSERT INTO projection_revisions VALUES(?,?,1)`, kind, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	paths := []string{"/api/v1/locations/tree", "/api/v1/categories", "/api/v1/tags"}
	for _, endpoint := range paths {
		t.Run(endpoint, func(t *testing.T) {
			for _, suffix := range []string{"", "?limit=1"} {
				response := respond(handler, domainRequest(http.MethodGet, endpoint+suffix, "", cookie, csrf, "", ""))
				if response.Code != http.StatusServiceUnavailable {
					t.Errorf("invalid first identity returned status %d", response.Code)
					continue
				}
				expectError(t, response, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE")
				if strings.Contains(response.Body.String(), "Private") || response.Header().Get("ETag") != "" ||
					response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Set-Cookie") != "" {
					t.Fatal("failed metadata page leaked a prefix, cookie or private source")
				}
			}
			expectError(t, respond(handler, domainRequest(http.MethodGet, endpoint, "", nil, "", "", "")), http.StatusUnauthorized, "AUTHENTICATION_REQUIRED")
		})
	}
	if t.Failed() {
		return
	}
	for _, kind := range []string{"location", "category", "tag"} {
		if _, err = conn.ExecContext(t.Context(), `DELETE FROM projection_revisions WHERE entity_type=? AND entity_id=''`, kind); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{`DELETE FROM locations WHERE id=''`, `DELETE FROM categories WHERE id=''`, `DELETE FROM tags WHERE id=''`} {
		if _, err = conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, endpoint := range paths {
		var first struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Next *string `json:"next_cursor"`
		}
		response := respond(handler, domainRequest(http.MethodGet, endpoint+"?limit=1", "", cookie, csrf, "", ""))
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &first) != nil || len(first.Data) != 1 || first.Data[0].ID != "\x00valid" || first.Next == nil {
			t.Fatal("valid NUL identity did not form a first page", endpoint, response.Code)
		}
		var last struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Next *string `json:"next_cursor"`
		}
		response = respond(handler, domainRequest(http.MethodGet, endpoint+"?limit=1&cursor="+url.QueryEscape(*first.Next), "", cookie, csrf, "", ""))
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &last) != nil || len(last.Data) != 1 || last.Data[0].ID != "z" || last.Next != nil {
			t.Fatal("signed metadata continuation failed", endpoint, response.Code)
		}
	}
}
