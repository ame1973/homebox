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

func TestCatalogOwnedHTTPFirstPagesWithholdEmptyIdentity(t *testing.T) {
	db, auth, _, cookie, csrf, path := recoveryHTTPFixture(t, false)
	handler := recoveryHTTPHandler(t, auth, nil)
	item := catalogReply(t, respond(handler, domainRequest(http.MethodPost, "/api/v1/items", `{"name":"Owned page fixture"}`, cookie, csrf, "owned-first-page-item", "")))

	// This additional test-only connection remains open until after the Store;
	// closing an earlier SQLite descriptor can drop process-scoped locks.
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
		label := []string{"Private invalid", "Private first", "Private last"}[index]
		for _, entry := range []struct {
			statement string
			args      []any
		}{
			{`INSERT INTO item_barcodes(id,item_id,symbology,raw_value,normalized_value,created_at) VALUES(?,?,'OTHER',?,?,'2026')`, []any{id, item.ID, label, label}},
			{`INSERT INTO item_aliases(id,item_id,alias,created_at) VALUES(?,?,?,'2026')`, []any{id, item.ID, label}},
			{`INSERT INTO item_attributes(id,item_id,attribute_key,attribute_value,created_at) VALUES(?,?,?,?,'2026')`, []any{id, item.ID, label, label}},
			{`INSERT INTO tags(id,name) VALUES(?,?)`, []any{id, label}},
			{`INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)`, []any{item.ID, id}},
			{`INSERT INTO projection_revisions SELECT 'item_tag',json_array(?,?),1`, []any{item.ID, id}},
		} {
			if _, err = tx.ExecContext(t.Context(), entry.statement, entry.args...); err != nil {
				t.Fatal(err)
			}
		}
		for _, kind := range []string{"barcode", "alias", "attribute", "tag"} {
			if _, err = tx.ExecContext(t.Context(), `INSERT INTO projection_revisions VALUES(?,?,1)`, kind, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}

	base := "/api/v1/items/" + item.ID
	alias := "/api/v1/item-tags-by-identity?id=" + url.QueryEscape(item.ID)
	endpoints := []string{base + "/barcodes", base + "/aliases", base + "/attributes", base + "/tags", alias}
	withQuery := func(endpoint, query string) string {
		if strings.Contains(endpoint, "?") {
			return endpoint + "&" + query
		}
		return endpoint + "?" + query
	}
	for _, endpoint := range endpoints {
		t.Run(endpoint, func(t *testing.T) {
			for _, requestPath := range []string{endpoint, withQuery(endpoint, "limit=1")} {
				response := respond(handler, domainRequest(http.MethodGet, requestPath, "", cookie, csrf, "", ""))
				if response.Code != http.StatusServiceUnavailable {
					t.Errorf("invalid first identity returned status %d", response.Code)
					continue
				}
				expectError(t, response, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE")
				if strings.Contains(response.Body.String(), "Private") || response.Header().Get("ETag") != "" ||
					response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Set-Cookie") != "" {
					t.Fatal("failed collection leaked a prefix, cookie or private source")
				}
			}
			expectError(t, respond(handler, domainRequest(http.MethodGet, endpoint, "", nil, "", "", "")), http.StatusUnauthorized, "AUTHENTICATION_REQUIRED")
		})
	}
	if t.Failed() {
		return
	}
	for _, statement := range []string{
		`DELETE FROM item_tags WHERE tag_id=''`,
		`DELETE FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=json_array(?, '')`,
		`DELETE FROM projection_revisions WHERE entity_type IN ('barcode','alias','attribute','tag') AND entity_id=''`,
		`DELETE FROM item_barcodes WHERE id=''`,
		`DELETE FROM item_aliases WHERE id=''`,
		`DELETE FROM item_attributes WHERE id=''`,
		`DELETE FROM tags WHERE id=''`,
	} {
		var args []any
		if strings.Contains(statement, "?") {
			args = append(args, item.ID)
		}
		if _, err = conn.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, endpoint := range endpoints {
		response := respond(handler, domainRequest(http.MethodGet, withQuery(endpoint, "limit=1"), "", cookie, csrf, "", ""))
		first := ownedPageReply(t, response)
		var id string
		if len(first.Data) != 1 || json.Unmarshal(first.Data[0]["id"], &id) != nil || id != "\x00valid" || first.NextCursor == nil {
			t.Fatal("valid NUL identity did not form a first page", endpoint, response.Code)
		}
		nextEndpoint := endpoint
		if endpoint == base+"/tags" {
			nextEndpoint = alias
		} else if endpoint == alias {
			nextEndpoint = base + "/tags"
		}
		nextPath := withQuery(nextEndpoint, "limit=1&cursor="+url.QueryEscape(*first.NextCursor))
		response = respond(handler, domainRequest(http.MethodGet, nextPath, "", cookie, csrf, "", ""))
		last := ownedPageReply(t, response)
		if len(last.Data) != 1 || json.Unmarshal(last.Data[0]["id"], &id) != nil || id != "z" || last.NextCursor != nil {
			t.Fatal("signed collection continuation failed", endpoint, response.Code)
		}
	}
}
