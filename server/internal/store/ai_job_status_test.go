package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const jobFixtureTime = "2026-11-27T11:12:13.123456789Z"

func jobStatusFixture(t *testing.T) (*Store, *Auth, *Catalog, string, string) {
	t.Helper()
	s, auth, _, _, token := completedAuthFixture(t)
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Job owner"})
	execSQL(t, s.db, `INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at)
 VALUES('job-image','private-storage-key',?,'image/png',1,1,1,?)`, strings.Repeat("a", 64), jobFixtureTime)
	seedMediaProjection(t, s, "job-image")
	return s, auth, catalog, token, item.ID
}

func seedJobStatus(t *testing.T, s *Store, id string, itemID, mediaID any, kind, status string) {
	t.Helper()
	execSQL(t, s.db, `INSERT INTO ai_jobs(id,kind,item_id,media_id,status,available_at,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?)`, id, kind, itemID, mediaID, status, jobFixtureTime, jobFixtureTime, jobFixtureTime)
}

func TestAIJobStatusPagesReadActualSourceAndExcludePrivateWorkerDetails(t *testing.T) {
	s, auth, _, token, item := jobStatusFixture(t)
	statuses := []string{"pending", "leased", "retry_wait", "completed", "failed", "cancelled"}
	kinds := []string{"ocr", "embedding", "classification", "rebuild", "ocr", "classification"}
	for i, status := range statuses {
		var owner, media any = item, nil
		if i == 1 {
			owner, media = nil, "job-image"
		} else if i == 2 {
			media = "job-image"
		}
		seedJobStatus(t, s, string(rune('a'+i)), owner, media, kinds[i], status)
	}
	execSQL(t, s.db, `UPDATE ai_jobs SET priority=31,attempts=7,model_id=?,model_revision=?,content_sha256=?,
 lease_owner=?,lease_expires_at=?,params_hash=?,error_message=? WHERE id='b'`,
		"model\x00家", "revision/😀", strings.Repeat("b", 64), "PrivateLeaseToken", jobFixtureTime, "PrivateParams", "PrivateErrorWithSecret")
	before := domainState(t, s)
	var all []AIJobStatus
	cursor := ""
	for {
		page, err := auth.PageAIJobStatus(t.Context(), token, cursor, 2, "")
		if err != nil || page.Data == nil {
			t.Fatal("job status page failed", page, err)
		}
		all = append(all, page.Data...)
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if len(all) != len(statuses) {
		t.Fatal("job pages omitted retained statuses", all)
	}
	for i, value := range all {
		if value.ID != string(rune('a'+i)) || value.Status != statuses[i] || value.Kind != kinds[i] ||
			value.AvailableAt != jobFixtureTime || value.CreatedAt != jobFixtureTime || value.UpdatedAt != jobFixtureTime {
			t.Fatal("job status did not preserve its exact source", value)
		}
	}
	value := all[1]
	if value.ItemID != nil || value.MediaID == nil || *value.MediaID != "job-image" ||
		value.ModelID == nil || *value.ModelID != "model\x00家" || value.ModelRevision == nil || *value.ModelRevision != "revision/😀" ||
		value.ContentSHA256 == nil || *value.ContentSHA256 != strings.Repeat("b", 64) ||
		value.LeaseExpiresAt == nil || *value.LeaseExpiresAt != jobFixtureTime || value.Priority != 31 || value.Attempts != 7 || !value.HasErrorMessage {
		t.Fatal("job status changed nullable or historical source fields", value)
	}
	if all[0].ItemID == nil || *all[0].ItemID != item || all[0].MediaID != nil || all[0].ModelID != nil ||
		all[0].ModelRevision != nil || all[0].ContentSHA256 != nil || all[0].LeaseExpiresAt != nil || all[0].HasErrorMessage {
		t.Fatal("job status invented optional source fields", all[0])
	}
	encoded, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"PrivateLeaseToken", "PrivateParams", "PrivateErrorWithSecret", "private-storage-key", `"revision":`, `"lease_owner":`, `"error_message":`} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("job status exposed private worker data or an invented job revision", private)
		}
	}
	filtered, err := auth.PageAIJobStatus(t.Context(), token, "", 50, "failed")
	if err != nil || len(filtered.Data) != 1 || filtered.Data[0].ID != "e" || filtered.NextCursor != nil {
		t.Fatal("status filter did not select the actual source", filtered, err)
	}
	empty, err := auth.PageAIJobStatus(t.Context(), token, "", 50, "cancelled")
	if err != nil || len(empty.Data) != 1 || empty.Data[0].ID != "f" {
		t.Fatal("cancelled source was omitted", empty, err)
	}
	after := domainState(t, s)
	for _, table := range []string{"ai_jobs", "items", "media", "ai_review_entries", "search_documents", "current_projections", "projection_revisions", "sync_changes", "mutation_events"} {
		if before[table] != after[table] {
			t.Fatal("job status read modified source or projections", table)
		}
	}
}

func TestAIJobStatusCursorScopeExpiryAndLiveChanges(t *testing.T) {
	s, auth, now, _, token := completedAuthFixture(t)
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Cursor owner"})
	for _, id := range []string{"a", "b", "c"} {
		seedJobStatus(t, s, id, item.ID, nil, "ocr", "pending")
	}
	first, err := auth.PageAIJobStatus(t.Context(), token, "", 1, "pending")
	if err != nil || len(first.Data) != 1 || first.Data[0].ID != "a" || first.NextCursor == nil {
		t.Fatal("job status cursor missing", first, err)
	}
	for _, input := range []struct {
		status, cursor string
		limit          int
	}{
		{"", *first.NextCursor, 1}, {"failed", *first.NextCursor, 1}, {"pending", *first.NextCursor, 2}, {"pending", *first.NextCursor + "x", 1},
	} {
		page, err := auth.PageAIJobStatus(t.Context(), token, input.cursor, input.limit, input.status)
		if !errors.Is(err, ErrInvalidCursor) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
			t.Fatal("cursor crossed its job status scope", page, err)
		}
	}
	_, fresh := login(t, auth)
	// This is a live continuation, so a job leaving the filter is not frozen.
	execSQL(t, s.db, "UPDATE ai_jobs SET status='completed' WHERE id='b'")
	next, err := auth.PageAIJobStatus(t.Context(), fresh, *first.NextCursor, 1, "pending")
	if err != nil || len(next.Data) != 1 || next.Data[0].ID != "c" || next.NextCursor != nil {
		t.Fatal("fresh session did not continue the live scope", next, err)
	}
	execSQL(t, s.db, "UPDATE ai_jobs SET status='completed' WHERE status='pending'")
	empty, err := auth.PageAIJobStatus(t.Context(), fresh, "", 10, "pending")
	if err != nil || empty.Data == nil || len(empty.Data) != 0 || empty.NextCursor != nil {
		t.Fatal("empty filtered result was not a complete empty page", empty, err)
	}
	*now = now.Add(metadataCursorLifetime)
	if page, err := auth.PageAIJobStatus(t.Context(), fresh, *first.NextCursor, 1, "pending"); !errors.Is(err, ErrInvalidCursor) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("expired cursor returned job status", page, err)
	}
}

func TestAIJobStatusRejectsCorruptSourceAndLookahead(t *testing.T) {
	for _, failure := range []struct{ name, statement string }{
		{"invalid id", "UPDATE ai_jobs SET id=CAST(X'ff' AS TEXT) WHERE id='b'"},
		{"oversized id", "UPDATE ai_jobs SET id=printf('%.*c',129,'x') WHERE id='b'"},
		{"unknown kind", "PRAGMA ignore_check_constraints=ON; UPDATE ai_jobs SET kind='unknown' WHERE id='b'; PRAGMA ignore_check_constraints=OFF"},
		{"unknown status", "PRAGMA ignore_check_constraints=ON; UPDATE ai_jobs SET status='unknown' WHERE id='b'; PRAGMA ignore_check_constraints=OFF"},
		{"negative attempts", "PRAGMA ignore_check_constraints=ON; UPDATE ai_jobs SET attempts=-1 WHERE id='b'; PRAGMA ignore_check_constraints=OFF"},
		{"unsafe attempts", "UPDATE ai_jobs SET attempts=9007199254740992 WHERE id='b'"},
		{"unsafe priority", "UPDATE ai_jobs SET priority=-9007199254740992 WHERE id='b'"},
		{"invalid model", "UPDATE ai_jobs SET model_id=CAST(X'ff' AS TEXT) WHERE id='b'"},
		{"oversized model", "UPDATE ai_jobs SET model_id=printf('%.*c',129,'x') WHERE id='b'"},
		{"empty model revision", "UPDATE ai_jobs SET model_revision='' WHERE id='b'"},
		{"invalid model revision", "UPDATE ai_jobs SET model_revision=CAST(X'ff' AS TEXT) WHERE id='b'"},
		{"oversized model revision", "UPDATE ai_jobs SET model_revision=printf('%.*c',129,'x') WHERE id='b'"},
		{"invalid digest", "UPDATE ai_jobs SET content_sha256='NOT-A-DIGEST' WHERE id='b'"},
		{"uppercase digest", "UPDATE ai_jobs SET content_sha256=printf('%.*c',64,'A') WHERE id='b'"},
		{"invalid available time", "UPDATE ai_jobs SET available_at='2026' WHERE id='b'"},
		{"oversized available time", "UPDATE ai_jobs SET available_at=printf('%.*c',36,'x') WHERE id='b'"},
		{"invalid creation time", "UPDATE ai_jobs SET created_at='not-an-instant' WHERE id='b'"},
		{"invalid update time", "UPDATE ai_jobs SET updated_at='0000-01-01T00:00:00Z' WHERE id='b'"},
		{"invalid lease time", "UPDATE ai_jobs SET lease_expires_at='secret' WHERE id='b'"},
		{"missing owner", "PRAGMA foreign_keys=OFF; UPDATE ai_jobs SET item_id='missing' WHERE id='b'; PRAGMA foreign_keys=ON"},
		{"missing media", "PRAGMA foreign_keys=OFF; UPDATE ai_jobs SET media_id='missing' WHERE id='b'; PRAGMA foreign_keys=ON"},
		{"no owner", "PRAGMA ignore_check_constraints=ON; UPDATE ai_jobs SET item_id=NULL,media_id=NULL WHERE id='b'; PRAGMA ignore_check_constraints=OFF"},
		{"corrupt owner", "UPDATE items SET name=CAST(X'ff' AS TEXT)"},
		{"corrupt media", "UPDATE media SET sha256='invalid' WHERE id='job-image'"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			s, auth, _, token, item := jobStatusFixture(t)
			seedJobStatus(t, s, "a", item, nil, "ocr", "pending")
			seedJobStatus(t, s, "b", item, "job-image", "ocr", "pending")
			execSQL(t, s.db, failure.statement)
			before := domainState(t, s)
			page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, "")
			if !errors.Is(err, ErrDomainState) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
				t.Fatal("invalid source or lookahead returned a job prefix", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
}

func TestAIJobStatusPreservesExactIdentitiesAndDoesNotSkipEmptyFirstID(t *testing.T) {
	s, auth, _, token, item := jobStatusFixture(t)
	ids := []string{strings.Repeat("\x00", 128), "a\x00家", strings.Repeat("😀", 128), "\U0010ffff"}
	for _, id := range ids {
		seedJobStatus(t, s, id, item, nil, "ocr", "pending")
	}
	cursor := ""
	for i, id := range ids {
		page, err := auth.PageAIJobStatus(t.Context(), token, cursor, 1, "")
		if err != nil || len(page.Data) != 1 || page.Data[0].ID != id || (page.NextCursor == nil) != (i == len(ids)-1) {
			t.Fatal("job continuation changed or skipped an identity", i, page, err)
		}
		if page.NextCursor != nil {
			cursor = *page.NextCursor
		}
	}
	seedJobStatus(t, s, "", item, nil, "ocr", "pending")
	before := domainState(t, s)
	if page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, ""); !errors.Is(err, ErrDomainState) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("empty first identity was skipped", page, err)
	}
	requireDomainState(t, s, before)
}

func TestAIJobStatusRequiresCompletedSessionAndReadsAfterActivity(t *testing.T) {
	s, auth, _, token, item := jobStatusFixture(t)
	seedJobStatus(t, s, "a", item, nil, "ocr", "pending")
	if page, err := auth.PageAIJobStatus(t.Context(), "invalid", "", 1, ""); !errors.Is(err, ErrAuthentication) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("invalid session read a job", page, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	if page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, ""); !errors.Is(err, ErrPasswordChangeRequired) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("incomplete session read a job", page, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=0")
	execSQL(t, s.db, `CREATE TRIGGER job_status_activity AFTER UPDATE OF last_seen_at ON sessions BEGIN
 UPDATE ai_jobs SET status='completed',error_message='PrivateLateError' WHERE id='a'; END`)
	page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, "")
	if err != nil || len(page.Data) != 1 || page.Data[0].Status != "completed" || !page.Data[0].HasErrorMessage {
		t.Fatal("job status was read before final session activity", page, err)
	}
	execSQL(t, s.db, "DROP TRIGGER job_status_activity")
	for _, failure := range []struct {
		name, timing, statement string
		want                    error
	}{
		{"ignored activity", "BEFORE", "SELECT RAISE(IGNORE)", ErrDomainState},
		{"revoked", "AFTER", "UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z' WHERE id=NEW.id", ErrAuthentication},
		{"epoch", "AFTER", "UPDATE sync_state SET dataset_epoch='changed-during-job-read' WHERE singleton=1", ErrAuthentication},
		{"password", "AFTER", "UPDATE admin_accounts SET must_change_password=1", ErrPasswordChangeRequired},
	} {
		t.Run(failure.name, func(t *testing.T) {
			execSQL(t, s.db, "CREATE TRIGGER job_status_late "+failure.timing+" UPDATE OF last_seen_at ON sessions BEGIN "+failure.statement+"; END")
			defer execSQL(t, s.db, "DROP TRIGGER job_status_late")
			before := domainState(t, s)
			page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, "")
			if !errors.Is(err, failure.want) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
				t.Fatal("failed final authorization exposed job status", page, err)
			}
			requireDomainState(t, s, before)
		})
	}
	execSQL(t, s.db, "CREATE TABLE job_status_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT")
	execSQL(t, s.db, "CREATE TRIGGER job_status_commit AFTER UPDATE OF last_seen_at ON sessions BEGIN INSERT INTO job_status_guard VALUES('missing'); END")
	before := domainState(t, s)
	if page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, ""); err == nil || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("failed commit returned job status", page, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM job_status_guard") != 0 {
		t.Fatal("failed commit retained its deferred row")
	}
}

func TestAIJobStatusConcurrentSourceChangesRemainAtomic(t *testing.T) {
	s, auth, _, token, item := jobStatusFixture(t)
	seedJobStatus(t, s, "a", item, nil, "ocr", "pending")
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		close(started)
		for i := 0; i < 40; i++ {
			status, attempts := "pending", 0
			if i%2 == 1 {
				status, attempts = "leased", 1
			}
			if _, err := s.db.ExecContext(t.Context(), "UPDATE ai_jobs SET status=?,attempts=? WHERE id='a'", status, attempts); err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	defer func() {
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}()
	<-started
	for i := 0; i < 40; i++ {
		page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, "")
		if err != nil || len(page.Data) != 1 {
			t.Fatal("concurrent job status read failed", page, err)
		}
		job := page.Data[0]
		if job.Status == "pending" && job.Attempts != 0 || job.Status == "leased" && job.Attempts != 1 ||
			job.Status != "pending" && job.Status != "leased" {
			t.Fatal("job status combined different source transactions", job)
		}
	}
}

func TestAIJobStatusCancellationWhileWaitingForSQLite(t *testing.T) {
	s, auth, _, token, _ := jobStatusFixture(t)
	held, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	page, err := auth.PageAIJobStatus(ctx, token, "", 1, "")
	if !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("canceled waiting read returned job status", page, err)
	}
}

func TestAIJobStatusRejectsInvalidInputAndIgnoresOpaquePrivateColumns(t *testing.T) {
	s, auth, _, token, item := jobStatusFixture(t)
	seedJobStatus(t, s, "a", item, nil, "ocr", "failed")
	execSQL(t, s.db, `UPDATE ai_jobs SET error_message=CAST(X'ff' AS TEXT)||printf('%.*c',200000,'e'),
 lease_owner=printf('%.*c',200000,'s'),params_hash=printf('%.*c',200000,'p') WHERE id='a'`)
	page, err := auth.PageAIJobStatus(t.Context(), token, "", 1, "")
	if err != nil || len(page.Data) != 1 || !page.Data[0].HasErrorMessage {
		t.Fatal("opaque private columns affected the bounded status view", page, err)
	}
	execSQL(t, s.db, "UPDATE ai_jobs SET status='completed',error_message='' WHERE id='a'")
	page, err = auth.PageAIJobStatus(t.Context(), token, "", 1, "")
	if err != nil || len(page.Data) != 1 || !page.Data[0].HasErrorMessage || page.Data[0].Status != "completed" {
		t.Fatal("an empty retained message was mistaken for a current failure", page, err)
	}
	execSQL(t, s.db, "UPDATE ai_jobs SET error_message=NULL WHERE id='a'")
	page, err = auth.PageAIJobStatus(t.Context(), token, "", 1, "")
	if err != nil || len(page.Data) != 1 || page.Data[0].HasErrorMessage {
		t.Fatal("a null retained message was not distinguished from an empty message", page, err)
	}
	for _, input := range []struct {
		cursor, status string
		limit          int
	}{
		{"", "", 0}, {"", "", 101}, {"", "leased ", 1}, {"", "unknown", 1}, {strings.Repeat("x", 2049), "", 1},
	} {
		if page, err := auth.PageAIJobStatus(t.Context(), token, input.cursor, input.limit, input.status); !errors.Is(err, ErrDomainInput) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
			t.Fatal("invalid job status input was accepted", page, err)
		}
	}
	var absent *Auth
	if page, err := absent.PageAIJobStatus(t.Context(), token, "", 1, ""); !errors.Is(err, ErrDomainInput) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("absent authenticator returned job status", page, err)
	}
	if page, err := auth.PageAIJobStatus(nil, token, "", 1, ""); !errors.Is(err, ErrDomainInput) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("nil context returned job status", page, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := auth.PageAIJobStatus(ctx, token, "", 1, ""); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(page, AIJobStatusPage{}) {
		t.Fatal("canceled context returned job status", page, err)
	}
}
