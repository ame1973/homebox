package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func seedDigestClaims(t *testing.T, s *Store, ids []string, digest string) {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for index, id := range ids {
		storage := fmt.Sprintf("private-digest-%s-%04d-%x", digest[:4], index, []byte(id))
		if _, err = tx.ExecContext(t.Context(), `INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,perceptual_hash,created_at)
 VALUES(?,?,?,'image/png',10,20,30,'old-unversioned!','2026')`, id, storage, digest); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(t.Context(), `INSERT INTO projection_revisions VALUES('media',?,7)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestMediaDigestClaimsPageReadsAllExactActualSources(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	library, err := NewMediaLibrary(auth)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	ids := []string{strings.Repeat("\x00", 128), "\x00Media\r\n", ".", "..", "a/b\\", "家😀", strings.Repeat("😀", 128), "\U0010ffff"}
	for index := 0; index < 205; index++ {
		ids = append(ids, fmt.Sprintf("media-%03d", index))
	}
	seedDigestClaims(t, s, ids, digest)
	seedDigestClaims(t, s, []string{"other-digest"}, strings.Repeat("b", 64))
	execSQL(t, s.db, `UPDATE media SET verification='verified' WHERE id='media-000'`)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Owner"})
	execSQL(t, s.db, `INSERT INTO media_links(id,media_id,item_id) VALUES('digest-link','media-000',?)`, item.ID)
	seedMediaLinkProjection(t, s, "digest-link")
	execSQL(t, s.db, `INSERT INTO ocr_results(id,media_id,raw_text,engine,engine_version,created_at)
 VALUES('digest-ocr','media-000','NeverPublishUnreviewedMediaOCR','fixture','1','2026')`)
	execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES('media','media-000',7,'{"poison":true}','2026')`)
	before := domainState(t, s)
	sort.Strings(ids)
	cursor, seen := "", []Media{}
	for {
		page, err := library.PageDigestClaims(t.Context(), token, digest, cursor, 50)
		if err != nil || page.Data == nil || len(page.Data) == 0 || len(page.Data) > 50 {
			t.Fatal("invalid actual source page", page, err)
		}
		for _, source := range page.Data {
			if len(seen) >= len(ids) || source.ID != ids[len(seen)] || source.SHA256 != digest || source.Revision != 7 || source.Width != 10 || source.Height != 20 || source.Bytes != 30 || source.ThumbURL != nil || source.ThumbSHA256 != nil {
				t.Fatal("source order or retained claims changed", source, len(seen))
			}
			if source.ID == "media-000" && source.Verification != "verified" || source.ID != "media-000" && source.Verification != "unverified" {
				t.Fatal("verification claim changed", source)
			}
			seen = append(seen, source)
		}
		if page.NextCursor == nil {
			break
		}
		if len(*page.NextCursor) > 2048 {
			t.Fatal("cursor exceeded its byte budget")
		}
		cursor = *page.NextCursor
	}
	if len(seen) != len(ids) {
		t.Fatal("lost or collapsed independently identified Media", len(seen), len(ids))
	}
	first, err := library.PageDigestClaims(t.Context(), token, digest, "", 1)
	if err != nil || first.NextCursor == nil || len(first.Data) != 1 || first.Data[0].ID != strings.Repeat("\x00", 128) {
		t.Fatal("invalid control identity page", first, err)
	}
	second, err := library.PageDigestClaims(t.Context(), token, digest, *first.NextCursor, 1)
	if err != nil || len(second.Data) != 1 || second.Data[0].ID != "\x00Media\r\n" {
		t.Fatal("control cursor changed identity", second, err)
	}
	encoded, err := json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-digest-", "storage_key", "perceptual_hash", "old-unversioned!", "NeverPublishUnreviewedMediaOCR", "poison"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("metadata discovery leaked an unrelated private field", private)
		}
	}
	after := domainState(t, s)
	for name, value := range before {
		if name != "sessions" && after[name] != value {
			t.Fatal("read changed source or projections", name)
		}
	}
	empty, err := library.PageDigestClaims(t.Context(), token, strings.Repeat("c", 64), "", 50)
	if err != nil || empty.Data == nil || len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("missing digest is not an explicit empty page", empty, err)
	}
}

func TestMediaDigestClaimsScopeAndRejectInvalidInput(t *testing.T) {
	s, _, auth, token := catalogFixture(t)
	library, err := NewMediaLibrary(auth)
	if err != nil {
		t.Fatal(err)
	}
	digest, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	seedDigestClaims(t, s, []string{"a", "b", "c"}, digest)
	first, err := library.PageDigestClaims(t.Context(), token, digest, "", 1)
	if err != nil || first.NextCursor == nil {
		t.Fatal("missing continuation", first, err)
	}
	cursor := *first.NextCursor
	parts := strings.Split(cursor, ".")
	if len(parts) != 2 {
		t.Fatal("invalid cursor envelope")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || strings.Contains(string(body), digest) || strings.Contains(string(body), token) {
		t.Fatal("cursor carried filter or credential", err)
	}
	var scope metadataCursor
	if err = json.Unmarshal(body, &scope); err != nil {
		t.Fatal(err)
	}
	scope.AdminID = "other-principal"
	foreign, err := encodeMetadataCursor(auth, "media-digest-claims-cursor-v1\x00"+digest, scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		digest, cursor string
		limit          int
	}{
		{other, cursor, 1}, {digest, cursor, 2}, {digest, cursor + "x", 1}, {digest, "unsigned", 1}, {digest, foreign, 1},
	} {
		page, err := library.PageDigestClaims(t.Context(), token, tc.digest, tc.cursor, tc.limit)
		if !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("cursor crossed scope or returned a prefix", page, err)
		}
	}
	global, err := library.Page(t.Context(), token, "", 1)
	if err != nil || global.NextCursor == nil {
		t.Fatal("missing global cursor", err)
	}
	if _, err = library.PageDigestClaims(t.Context(), token, digest, *global.NextCursor, 1); !errors.Is(err, ErrInvalidCursor) {
		t.Fatal("global cursor crossed scope", err)
	}
	if _, err = library.Page(t.Context(), token, cursor, 1); !errors.Is(err, ErrInvalidCursor) {
		t.Fatal("digest cursor crossed scope", err)
	}
	if _, err = library.PageDigestClaims(t.Context(), cursor, digest, "", 1); !errors.Is(err, ErrAuthentication) {
		t.Fatal("cursor authenticated as a session", err)
	}
	for _, tc := range []struct {
		digest, cursor string
		limit          int
	}{
		{"", "", 1}, {strings.Repeat("A", 64), "", 1}, {digest + "\n", "", 1}, {digest[:63], "", 1}, {strings.Repeat("g", 64), "", 1},
		{digest, "", 0}, {digest, "", 101}, {digest, strings.Repeat("x", 2049), 1},
	} {
		page, err := library.PageDigestClaims(t.Context(), token, tc.digest, tc.cursor, tc.limit)
		if !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
			t.Fatal("invalid input returned a page", page, err)
		}
	}
	base := auth.now()
	auth.now = func() time.Time { return base.Add(metadataCursorLifetime) }
	if page, err := library.PageDigestClaims(t.Context(), token, digest, cursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("expired cursor returned a page", page, err)
	}
	auth.now = func() time.Time { return base }
	if _, err = auth.Logout(t.Context(), token, "digest-claims-logout"); err != nil {
		t.Fatal(err)
	}
	_, token = login(t, auth)
	if page, err := library.PageDigestClaims(t.Context(), token, digest, cursor, 1); err != nil || len(page.Data) != 1 || page.Data[0].ID != "b" {
		t.Fatal("fresh same-principal session could not continue", page, err)
	}
	execSQL(t, s.db, `UPDATE sync_state SET dataset_epoch='digest-restored-epoch'`)
	_, token = login(t, auth)
	if page, err := library.PageDigestClaims(t.Context(), token, digest, cursor, 1); !errors.Is(err, ErrInvalidCursor) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("cursor crossed dataset epoch", page, err)
	}
}

func TestMediaDigestClaimsWithholdInvalidFirstOrLookaheadSource(t *testing.T) {
	s, _, auth, token := catalogFixture(t)
	library, err := NewMediaLibrary(auth)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	seedDigestClaims(t, s, []string{"a", "b"}, digest)
	for _, tc := range []struct{ name, corrupt, restore string }{
		{"missing counter", `DELETE FROM projection_revisions WHERE entity_type='media' AND entity_id='b'`, `INSERT INTO projection_revisions VALUES('media','b',7)`},
		{"invalid MIME", `UPDATE media SET mime_type=CAST(x'ff' AS TEXT) WHERE id='b'`, `UPDATE media SET mime_type='image/png' WHERE id='b'`},
		{"unsupported verified MIME", `UPDATE media SET verification='verified',mime_type='image/heic' WHERE id='b'`, `UPDATE media SET verification='unverified',mime_type='image/png' WHERE id='b'`},
		{"invalid retained perceptual text", `UPDATE media SET perceptual_hash='x' WHERE id='b'`, `UPDATE media SET perceptual_hash='old-unversioned!' WHERE id='b'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execSQL(t, s.db, tc.corrupt)
			defer execSQL(t, s.db, tc.restore)
			before := domainState(t, s)
			for _, limit := range []int{1, 2} {
				page, err := library.PageDigestClaims(t.Context(), token, digest, "", limit)
				if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
					t.Fatal("corrupt source or lookahead returned a prefix", page, err)
				}
			}
			requireDomainState(t, s, before)
		})
	}
	seedDigestClaims(t, s, []string{""}, digest)
	before := domainState(t, s)
	if page, err := library.PageDigestClaims(t.Context(), token, digest, "", 1); !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("invalid empty first identity was skipped", page, err)
	}
	requireDomainState(t, s, before)
	execSQL(t, s.db, `DELETE FROM projection_revisions WHERE entity_type='media' AND entity_id=''; DELETE FROM media WHERE id=''`)
	oversized := strings.Repeat("😀", 129)
	seedDigestClaims(t, s, []string{oversized}, digest)
	before = domainState(t, s)
	if page, err := library.PageDigestClaims(t.Context(), token, digest, "", 100); !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("oversized matching identity returned a prefix", page, err)
	}
	requireDomainState(t, s, before)
	execSQL(t, s.db, `DELETE FROM projection_revisions WHERE entity_type='media' AND entity_id=?`, oversized)
	execSQL(t, s.db, `DELETE FROM media WHERE id=?`, oversized)
	seedDigestClaims(t, s, []string{"invalid-utf8"}, digest)
	execSQL(t, s.db, `UPDATE media SET id=CAST(x'ff' AS TEXT) WHERE id='invalid-utf8'`)
	before = domainState(t, s)
	if page, err := library.PageDigestClaims(t.Context(), token, digest, "", 100); !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("invalid UTF-8 identity returned a prefix", page, err)
	}
	requireDomainState(t, s, before)
}

func TestMediaDigestClaimsReadAfterActivityAndWithholdFailures(t *testing.T) {
	s, _, auth, token := catalogFixture(t)
	library, err := NewMediaLibrary(auth)
	if err != nil {
		t.Fatal(err)
	}
	digest, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	seedDigestClaims(t, s, []string{"a", "b"}, digest)
	seedDigestClaims(t, s, []string{"joined"}, other)
	execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER digest_change_after_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE media SET sha256='%s' WHERE id='joined'; END`, digest))
	page, err := library.PageDigestClaims(t.Context(), token, digest, "", 100)
	if err != nil || len(page.Data) != 3 || page.Data[2].ID != "joined" {
		t.Fatal("source was read before activity", page, err)
	}
	execSQL(t, s.db, `DROP TRIGGER digest_change_after_activity`)
	for _, tc := range []struct {
		name, setup, cleanup string
		want                 error
	}{
		{"activity failure", `CREATE TRIGGER fail_digest_read BEFORE UPDATE ON sessions BEGIN SELECT RAISE(ABORT,'activity failure'); END`, `DROP TRIGGER fail_digest_read`, nil},
		{"ignored activity", `CREATE TRIGGER fail_digest_read BEFORE UPDATE ON sessions BEGIN SELECT RAISE(IGNORE); END`, `DROP TRIGGER fail_digest_read`, ErrDomainState},
		{"late password", `CREATE TRIGGER fail_digest_read AFTER UPDATE ON sessions BEGIN UPDATE admin_accounts SET must_change_password=1; END`, `DROP TRIGGER fail_digest_read`, ErrPasswordChangeRequired},
		{"late epoch", `CREATE TRIGGER fail_digest_read AFTER UPDATE ON sessions BEGIN UPDATE sync_state SET dataset_epoch='late-change'; END`, `DROP TRIGGER fail_digest_read`, ErrAuthentication},
		{"late revocation", `CREATE TRIGGER fail_digest_read AFTER UPDATE OF last_seen_at ON sessions BEGIN UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id; END`, `DROP TRIGGER fail_digest_read`, ErrAuthentication},
		{"deferred commit", `CREATE TABLE digest_read_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED); CREATE TRIGGER fail_digest_read AFTER UPDATE ON sessions BEGIN INSERT INTO digest_read_guard VALUES('missing'); END`, `DROP TRIGGER fail_digest_read; DROP TABLE digest_read_guard`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execSQL(t, s.db, tc.setup)
			defer execSQL(t, s.db, tc.cleanup)
			before := domainState(t, s)
			page, err := library.PageDigestClaims(t.Context(), token, digest, "", 1)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || !reflect.ValueOf(page).IsZero() {
				t.Fatal("failed transaction returned a prefix or the wrong error", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
	secret := auth.serverSecret
	auth.serverSecret = nil
	page, err = library.PageDigestClaims(t.Context(), token, digest, "", 1)
	auth.serverSecret = secret
	if !errors.Is(err, ErrDomainState) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("failed signing returned a page", page, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err = library.PageDigestClaims(ctx, token, digest, "", 1); !errors.Is(err, context.Canceled) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("canceled read returned a page", page, err)
	}
	if page, err = library.PageDigestClaims(nil, token, digest, "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("nil context returned a page", page, err)
	}
	var missing *MediaLibrary
	if page, err = missing.PageDigestClaims(t.Context(), token, digest, "", 1); !errors.Is(err, ErrDomainInput) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("nil library returned a page", page, err)
	}
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if page, err := listMediaDigestClaims(t.Context(), tx, digest, "", 1); !errors.Is(err, sql.ErrTxDone) || !reflect.ValueOf(page).IsZero() {
		t.Fatal("closed transaction returned a source prefix", page, err)
	}
}
