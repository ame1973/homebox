//go:build linux

package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestHoldingHTTPFirstPagesWithholdInvalidEmptyIdentities(t *testing.T) {
	for _, kind := range []string{"unit", "stock"} {
		t.Run(kind, func(t *testing.T) {
			db, auth, _, cookie, csrf, path := recoveryHTTPFixture(t, false)
			handler := recoveryHTTPHandler(t, auth, nil)
			itemBody := `{"name":"Unit owner"}`
			if kind == "stock" {
				itemBody = `{"name":"Stock owner","tracking_mode":"quantity"}`
			}
			item := catalogReply(t, respond(handler, domainRequest(http.MethodPost, "/api/v1/items", itemBody, cookie, csrf, "first-holding-item", "")))
			endpoint, field := "/api/v1/items/"+item.ID+"/units", "id"
			if kind == "stock" {
				endpoint, field = "/api/v1/inventory", "location_id"
			}

			// Keep the test-only SQLite connection until after Store.Close: an
			// earlier descriptor close can drop process-scoped SQLite locks.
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
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := conn.ExecContext(t.Context(), statement, args...); err != nil {
					t.Fatal(err)
				}
			}
			for index, id := range []string{"\x00valid", "z"} {
				if kind == "unit" {
					exec(`INSERT INTO item_units(id,item_id,asset_code,created_at,updated_at) VALUES(?,?,?,'2026','2026')`, id, item.ID, fmt.Sprintf("PRIVATE-UNIT-%d", index))
					exec(`INSERT INTO projection_revisions VALUES('unit',?,1)`, id)
				} else {
					exec(`INSERT INTO locations(id,code,name,created_at,updated_at) VALUES(?,?,?,'2026','2026')`, id, fmt.Sprintf("PRIVATE-PLACE-%d", index), "Private place")
					exec(`INSERT INTO stock_balances VALUES(?,?,0,'2026')`, item.ID, id)
					exec(`INSERT INTO projection_revisions SELECT 'stock',json_array(?,?),1`, item.ID, id)
				}
			}
			first := ownedPageReply(t, respond(handler, domainRequest(http.MethodGet, endpoint+"?limit=1", "", cookie, csrf, "", "")))
			var id string
			if len(first.Data) != 1 || json.Unmarshal(first.Data[0][field], &id) != nil || id != "\x00valid" || first.NextCursor == nil {
				t.Fatal("valid NUL identity did not produce a first page")
			}

			if kind == "unit" {
				exec(`INSERT INTO item_units(id,item_id,asset_code,created_at,updated_at) VALUES('',?,'PRIVATE-INVALID-UNIT','2026','2026')`, item.ID)
				exec(`INSERT INTO projection_revisions VALUES('unit','',1)`)
			} else {
				exec(`INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES('','PRIVATE-INVALID-ITEM','quantity','2026','2026')`)
				exec(`INSERT INTO projection_revisions VALUES('item','',1)`)
				exec(`INSERT INTO locations(id,code,name,created_at,updated_at) VALUES('','PRIVATE-EMPTY-PLACE','Private invalid place','2026','2026')`)
				exec(`INSERT INTO stock_balances VALUES('','',1,'2026')`)
				exec(`INSERT INTO projection_revisions SELECT 'stock',json_array('',''),1`)
			}
			for _, query := range []string{"", "?limit=1", "?limit=100"} {
				response := respond(handler, domainRequest(http.MethodGet, endpoint+query, "", cookie, csrf, "", ""))
				if response.Code != http.StatusServiceUnavailable {
					t.Errorf("invalid initial identity returned HTTP %d for %s", response.Code, query)
					continue
				}
				expectError(t, response, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE")
				if response.Header().Get("ETag") != "" || strings.Contains(response.Body.String(), "PRIVATE-") || strings.Contains(response.Body.String(), "next_cursor") {
					t.Fatal("failed holding page exposed private source or a page prefix")
				}
			}
			expectError(t, respond(handler, domainRequest(http.MethodGet, endpoint, "", nil, "", "", "")), http.StatusUnauthorized, "AUTHENTICATION_REQUIRED")
			if kind == "stock" {
				selected := ownedPageReply(t, respond(handler, domainRequest(http.MethodGet, endpoint+"?limit=1&item_id="+url.QueryEscape(item.ID), "", cookie, csrf, "", "")))
				if len(selected.Data) != 1 || selected.NextCursor == nil {
					t.Fatal("exact Item filter scanned another owner's invalid Stock")
				}
			}
			next := ownedPageReply(t, respond(handler, domainRequest(http.MethodGet, endpoint+"?limit=1&cursor="+url.QueryEscape(*first.NextCursor), "", cookie, csrf, "", "")))
			if len(next.Data) != 1 || json.Unmarshal(next.Data[0][field], &id) != nil || id != "z" || next.NextCursor != nil {
				t.Fatal("live continuation rescanned an earlier invalid identity")
			}
		})
	}
}
