package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func testSnapshotBuildLimits() syncSnapshotBuildLimits {
	return syncSnapshotBuildLimits{Page: syncPageLimits{Records: 3, PayloadBytes: 1 << 20, PageBytes: 2 << 20}, MaxRows: 10000, MaxBytes: 16 << 20}
}

func TestCreateSyncSnapshotFreezesAllKindsAndStartsDeltaAtWatermark(t *testing.T) {
	s, auth, token := syncAllCoverageFixture(t)
	locations, err := NewLocations(auth)
	if err != nil {
		t.Fatal(err)
	}
	removed := createLocation(t, locations, token, "BEFORE-SNAPSHOT-DELETE", nil)
	before := currentProjectionState(t, s)
	status, err := auth.ReadSyncStatus(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits())
	if err != nil || signed == "" {
		t.Fatal("authoritative snapshot creation failed", err)
	}
	later := createLocation(t, locations, token, "AFTER-SNAPSHOT-WATERMARK", nil)
	if _, err = locations.Delete(t.Context(), token, "snapshot-after-delete", removed.ID, removed.Revision); err != nil {
		t.Fatal(err)
	}
	actual := make(map[projectionKey]projectionValue)
	previousKind, previousID := "", ""
	var deltaCursor string
	for {
		page, err := auth.readSyncSnapshotPage(t.Context(), token, signed, testSnapshotBuildLimits().Page)
		if err != nil || page.HighWatermark != status.HighWatermark || page.DatasetEpoch != status.DatasetEpoch || page.ServerInstanceID != status.ServerInstanceID {
			t.Fatal("created snapshot did not retain its original scope", err)
		}
		for _, record := range page.Records {
			if len(actual) != 0 && (record.EntityType < previousKind || record.EntityType == previousKind && record.EntityID <= previousID) {
				t.Fatal("snapshot rows are not in deterministic order")
			}
			key := projectionKey{record.EntityType, record.EntityID}
			if _, duplicate := actual[key]; duplicate || strings.Contains(string(record.Payload), "PrivateUnreviewed") {
				t.Fatal("snapshot duplicated a row or exposed pending OCR", key)
			}
			actual[key] = projectionValue{Revision: record.EntityRevision, Payload: string(record.Payload)}
			previousKind, previousID = key.kind, key.id
		}
		if page.Complete {
			if page.NextCursor != "" || page.DeltaCursor == "" {
				t.Fatal("final snapshot page did not provide only its delta cursor")
			}
			deltaCursor = page.DeltaCursor
			break
		}
		if page.NextCursor == "" || page.DeltaCursor != "" || len(page.Records) == 0 {
			t.Fatal("intermediate snapshot page did not advance safely")
		}
		signed = page.NextCursor
	}
	if !reflect.DeepEqual(before, actual) {
		t.Fatal("snapshot did not preserve exact pre-mutation projection bytes")
	}
	delta, err := auth.readSyncDeltaPage(t.Context(), token, deltaCursor, syncPageLimits{Records: 20, PayloadBytes: 1 << 20, PageBytes: 2 << 20})
	if err != nil || delta.HighWatermark <= status.HighWatermark {
		t.Fatal("delta did not start at the snapshot watermark", err)
	}
	found, foundDelete := false, false
	for _, change := range delta.Changes {
		found = found || change.Record.EntityType == "location" && change.Record.EntityID == later.ID && change.Record.Operation == "upsert"
		foundDelete = foundDelete || change.Record.EntityType == "location" && change.Record.EntityID == removed.ID && change.Record.Operation == "delete" && change.Record.Payload == nil
	}
	if !found || !foundDelete {
		t.Fatal("post-snapshot upsert and tombstone were not available through delta")
	}
	status, err = auth.ReadSyncStatus(t.Context(), token)
	if err != nil || status.BootstrapReady || status.RetentionEnabled {
		t.Fatal("private snapshot producer enabled public synchronization", err)
	}
}

func TestCreateSyncSnapshotHandlesEmptyAndMultiPageSources(t *testing.T) {
	s, locations, auth, token := locationFixture(t)
	limits := testSnapshotBuildLimits()
	signed, err := auth.createSyncSnapshot(t.Context(), token, limits)
	if err != nil {
		t.Fatal("empty snapshot failed", err)
	}
	page, err := auth.readSyncSnapshotPage(t.Context(), token, signed, limits.Page)
	if err != nil || !page.Complete || len(page.Records) != 0 || page.DeltaCursor == "" {
		t.Fatal("empty snapshot did not complete", page, err)
	}
	ids := make([]string, 0, 207)
	for index := 0; index < 205; index++ {
		ids = append(ids, fmt.Sprintf("snapshot-%03d", index))
	}
	ids = append(ids, "snapshot-098\x00-家庭", strings.Repeat("😀", 128))
	seedSyncCoverageLocations(t, s, ids)
	// This adds a real post-seed source mutation but does not backfill the seeded fixture history.
	createLocation(t, locations, token, "SNAPSHOT-AFTER-SEED", nil)
	before := currentProjectionState(t, s)
	limits.Page.Records = 17
	signed, err = auth.createSyncSnapshot(t.Context(), token, limits)
	if err != nil {
		t.Fatal("multi-page snapshot failed", err)
	}
	actual := make(map[projectionKey]projectionValue)
	for {
		page, err = auth.readSyncSnapshotPage(t.Context(), token, signed, limits.Page)
		if err != nil {
			t.Fatal("multi-page snapshot could not be read", err)
		}
		for _, record := range page.Records {
			key := projectionKey{record.EntityType, record.EntityID}
			if _, exists := actual[key]; exists {
				t.Fatal("snapshot repeated an identity", key)
			}
			actual[key] = projectionValue{Revision: record.EntityRevision, Payload: string(record.Payload)}
		}
		if page.Complete {
			break
		}
		if page.NextCursor == "" || len(page.Records) == 0 {
			t.Fatal("snapshot continuation failed to progress")
		}
		signed = page.NextCursor
	}
	if !reflect.DeepEqual(actual, before) || len(actual) != len(ids)+1 {
		t.Fatal("multi-page snapshot skipped or altered a source", len(actual))
	}
}

func requireNoSnapshotProducerWrites(t *testing.T, s *Store, before map[string]string) {
	t.Helper()
	requireDomainState(t, s, before)
	for _, table := range []string{"sync_snapshots", "sync_snapshot_rows", "sync_snapshot_row_proofs", "sync_snapshot_seals", "sync_snapshot_signer", "sync_search_signer", "auth_keyed_receipt_secret"} {
		if scalar[int64](t, s.db, "SELECT COUNT(*) FROM "+table) != 0 {
			t.Fatal("failed snapshot retained transactional state", table)
		}
	}
}

func TestCreateSyncSnapshotRejectsBudgetsAndIncompleteSource(t *testing.T) {
	s, locations, auth, token := locationFixture(t)
	createLocation(t, locations, token, "SNAPSHOT-BUDGET-A", nil)
	createLocation(t, locations, token, "SNAPSHOT-BUDGET-B", nil)
	before := domainState(t, s)
	for _, test := range []struct {
		name   string
		limits syncSnapshotBuildLimits
		want   error
	}{
		{"rows", syncSnapshotBuildLimits{Page: testSnapshotBuildLimits().Page, MaxRows: 1, MaxBytes: 1 << 20}, errSyncSnapshotBudget},
		{"bytes", syncSnapshotBuildLimits{Page: testSnapshotBuildLimits().Page, MaxRows: 100, MaxBytes: 1}, errSyncSnapshotBudget},
		{"record bytes", syncSnapshotBuildLimits{Page: syncPageLimits{Records: 1, PayloadBytes: 1, PageBytes: 2}, MaxRows: 100, MaxBytes: 1 << 20}, errSyncPayloadTooLarge},
		{"invalid row limit", syncSnapshotBuildLimits{Page: testSnapshotBuildLimits().Page, MaxBytes: 1}, ErrDomainInput},
		{"invalid page", syncSnapshotBuildLimits{MaxRows: 1, MaxBytes: 1}, ErrDomainInput},
	} {
		t.Run(test.name, func(t *testing.T) {
			signed, err := auth.createSyncSnapshot(t.Context(), token, test.limits)
			if !errors.Is(err, test.want) || signed != "" {
				t.Fatal("invalid budget created a snapshot", err)
			}
			requireNoSnapshotProducerWrites(t, s, before)
		})
	}
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='location' AND entity_id=(SELECT id FROM locations ORDER BY id LIMIT 1)")
	damaged := domainState(t, s)
	if signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); !errors.Is(err, errSyncLocationUncovered) || signed != "" {
		t.Fatal("incomplete source created a snapshot", err)
	}
	requireNoSnapshotProducerWrites(t, s, damaged)
}

func TestCreateSyncSnapshotAcceptsExactSourceBudgets(t *testing.T) {
	s, locations, auth, token := locationFixture(t)
	createLocation(t, locations, token, "SNAPSHOT-EXACT-BUDGET-A", nil)
	createLocation(t, locations, token, "SNAPSHOT-EXACT-BUDGET-B", nil)
	current := currentProjectionState(t, s)
	var totalBytes int64
	maxPayload, maxRecord := 0, 0
	for key, value := range current {
		payload := len(value.Payload)
		size := len(key.kind) + len(key.id) + len("upsert") + payload
		totalBytes += int64(size)
		maxPayload, maxRecord = max(maxPayload, payload), max(maxRecord, size)
	}
	limits := syncSnapshotBuildLimits{Page: syncPageLimits{Records: 2, PayloadBytes: maxPayload, PageBytes: maxRecord}, MaxRows: int64(len(current)), MaxBytes: totalBytes}
	before := domainState(t, s)
	tooSmall := limits
	tooSmall.MaxBytes--
	if signed, err := auth.createSyncSnapshot(t.Context(), token, tooSmall); !errors.Is(err, errSyncSnapshotBudget) || signed != "" {
		t.Fatal("one-byte-short total budget returned a cursor", err)
	}
	requireNoSnapshotProducerWrites(t, s, before)
	signed, err := auth.createSyncSnapshot(t.Context(), token, limits)
	if err != nil {
		t.Fatal("exact row and byte budgets were rejected", err)
	}
	var count int
	for {
		page, err := auth.readSyncSnapshotPage(t.Context(), token, signed, limits.Page)
		if err != nil || len(page.Records) == 0 {
			t.Fatal("byte-limited snapshot page failed to advance", err)
		}
		count += len(page.Records)
		if page.Complete {
			break
		}
		signed = page.NextCursor
	}
	if count != len(current) {
		t.Fatal("byte-limited pages did not return all current rows", count)
	}
}

func TestSnapshotFingerprintBoundsFrozenRows(t *testing.T) {
	s, locations, auth, token := locationFixture(t)
	createLocation(t, locations, token, "SNAPSHOT-FROZEN-BUDGET-A", nil)
	createLocation(t, locations, token, "SNAPSHOT-FROZEN-BUDGET-B", nil)
	limits := testSnapshotBuildLimits()
	signed, err := auth.createSyncSnapshot(t.Context(), token, limits)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := auth.readSyncSnapshotMetadata(t.Context(), token, signed)
	if err != nil {
		t.Fatal(err)
	}
	before := domainState(t, s)
	withQueryOnlySearchTx(t, s, func(tx *sql.Tx) {
		for _, test := range []struct {
			name   string
			limits syncSnapshotBuildLimits
		}{
			{"rows", syncSnapshotBuildLimits{Page: limits.Page, MaxRows: 1, MaxBytes: limits.MaxBytes}},
			{"bytes", syncSnapshotBuildLimits{Page: limits.Page, MaxRows: limits.MaxRows, MaxBytes: 1}},
		} {
			t.Run(test.name, func(t *testing.T) {
				fingerprint, err := auth.fingerprintSyncSnapshotRows(t.Context(), tx, metadata, test.limits)
				if !errors.Is(err, errSyncSnapshotBudget) || fingerprint != (syncSnapshotFingerprint{}) {
					t.Fatal("oversized frozen snapshot returned a partial fingerprint", err)
				}
			})
		}
	})
	requireDomainState(t, s, before)
}

func TestCreateSyncSnapshotRollsBackLateTriggeredChanges(t *testing.T) {
	for _, target := range []string{"signer", "manifest", "row", "row-proof", "seal", "ignored-manifest", "ignored-row", "ignored-proof", "ignored-seal", "changed-manifest", "changed-row", "watermark", "session", "search-signer", "session-search-signer", "secret"} {
		t.Run(target, func(t *testing.T) {
			s, locations, auth, token := locationFixture(t)
			location := createLocation(t, locations, token, "SNAPSHOT-TRIGGER-A", nil)
			createLocation(t, locations, token, "SNAPSHOT-TRIGGER-B", nil)
			// Keep the same source/projection count and revision while changing real content.
			change := fmt.Sprintf("UPDATE locations SET name='Changed after observation' WHERE id='%s'; UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','Changed after observation') WHERE entity_type='location' AND entity_id='%s';", location.ID, location.ID)
			var trigger string
			switch target {
			case "signer":
				trigger = "AFTER INSERT ON sync_snapshot_signer BEGIN " + change + " END"
			case "manifest":
				trigger = "AFTER INSERT ON sync_snapshots BEGIN " + change + " END"
			case "row":
				trigger = "AFTER INSERT ON sync_snapshot_rows WHEN NEW.ordinal=0 BEGIN " + change + " END"
			case "row-proof":
				trigger = "AFTER INSERT ON sync_snapshot_row_proofs WHEN NEW.ordinal=0 BEGIN " + change + " END"
			case "seal":
				trigger = "AFTER INSERT ON sync_snapshot_seals BEGIN " + change + " END"
			case "ignored-manifest":
				trigger = "BEFORE INSERT ON sync_snapshots BEGIN SELECT RAISE(IGNORE); END"
			case "ignored-row":
				trigger = "BEFORE INSERT ON sync_snapshot_rows BEGIN SELECT RAISE(IGNORE); END"
			case "ignored-proof":
				trigger = "BEFORE INSERT ON sync_snapshot_row_proofs BEGIN SELECT RAISE(IGNORE); END"
			case "ignored-seal":
				trigger = "BEFORE INSERT ON sync_snapshot_seals BEGIN SELECT RAISE(IGNORE); END"
			case "changed-manifest":
				trigger = "AFTER INSERT ON sync_snapshot_rows WHEN NEW.ordinal=0 BEGIN UPDATE sync_snapshots SET high_watermark=0 WHERE id=NEW.snapshot_id; END"
			case "changed-row":
				trigger = "AFTER INSERT ON sync_snapshot_rows WHEN NEW.ordinal=0 BEGIN UPDATE sync_snapshot_rows SET payload_json=json_set(payload_json,'$.name','Altered frozen row') WHERE snapshot_id=NEW.snapshot_id AND ordinal=NEW.ordinal; END"
			case "watermark":
				trigger = "AFTER INSERT ON sync_snapshot_seals BEGIN INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) VALUES('location','injected','delete',1,NULL,'2026-11-27T00:00:00Z'); END"
			case "session":
				trigger = "AFTER INSERT ON sync_snapshot_seals BEGIN UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z'; END"
			case "search-signer", "session-search-signer":
				proof := hex.EncodeToString(syncSearchSignerProof(auth.serverSecret))
				timing := "AFTER INSERT ON sync_snapshot_seals"
				if target == "session-search-signer" {
					timing = "AFTER UPDATE OF last_seen_at ON sessions"
				}
				trigger = timing + " BEGIN INSERT INTO sync_search_signer VALUES(1,X'" + proof + "'); END"
			case "secret":
				trigger = "AFTER INSERT ON sync_snapshot_seals BEGIN UPDATE auth_server_secret SET key_bytes=zeroblob(32); END"
			}
			execSQL(t, s.db, "CREATE TRIGGER snapshot_producer_test "+trigger)
			before := domainState(t, s)
			secret := bytes.Clone(scalar[[]byte](t, s.db, "SELECT key_bytes FROM auth_server_secret WHERE singleton=1"))
			want := error(ErrDomainState)
			switch target {
			case "changed-row":
				want = errSyncSnapshotUnproven
			case "session":
				want = ErrAuthentication
			case "search-signer", "session-search-signer", "secret":
				want = ErrAuthState
			}
			if signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); !errors.Is(err, want) || signed != "" {
				t.Fatal("late triggered change produced a snapshot or failed unexpectedly", target, err)
			}
			requireNoSnapshotProducerWrites(t, s, before)
			if !bytes.Equal(secret, scalar[[]byte](t, s.db, "SELECT key_bytes FROM auth_server_secret WHERE singleton=1")) {
				t.Fatal("failed snapshot changed the actual signer key")
			}
		})
	}
}

func TestCreateSyncSnapshotWithholdsExpiredAndFailedCommits(t *testing.T) {
	t.Run("expires before commit", func(t *testing.T) {
		s, auth, now, _, token := completedAuthFixture(t)
		locations, err := NewLocations(auth)
		if err != nil {
			t.Fatal(err)
		}
		createLocation(t, locations, token, "SNAPSHOT-EXPIRING", nil)
		base, calls := *now, 0
		auth.now = func() time.Time {
			calls++
			if calls >= 6 {
				return base.Add(syncSnapshotLifetime)
			}
			return base
		}
		before := domainState(t, s)
		if signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); !errors.Is(err, ErrSyncSnapshotExpired) || signed != "" || calls < 6 {
			t.Fatal("an expired producer returned a cursor", err, calls)
		}
		requireNoSnapshotProducerWrites(t, s, before)
	})
	t.Run("deferred commit failure", func(t *testing.T) {
		s, locations, auth, token := locationFixture(t)
		createLocation(t, locations, token, "SNAPSHOT-COMMIT-FAILURE", nil)
		execSQL(t, s.db, "CREATE TABLE snapshot_create_commit_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT")
		execSQL(t, s.db, "CREATE TRIGGER snapshot_create_commit_failure AFTER INSERT ON sync_snapshot_seals BEGIN INSERT INTO snapshot_create_commit_guard VALUES('missing'); END")
		before := domainState(t, s)
		if signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); err == nil || signed != "" {
			t.Fatal("failed commit returned a snapshot cursor", err)
		}
		requireNoSnapshotProducerWrites(t, s, before)
		if scalar[int](t, s.db, "SELECT COUNT(*) FROM snapshot_create_commit_guard") != 0 {
			t.Fatal("failed commit retained the deferred write")
		}
	})
}

func TestCreateSyncSnapshotSerializesConcurrentMutation(t *testing.T) {
	_, auth, now, _, token := completedAuthFixture(t)
	locations, err := NewLocations(auth)
	if err != nil {
		t.Fatal(err)
	}
	first := createLocation(t, locations, token, "SNAPSHOT-CONCURRENT-FIRST", nil)
	base := *now
	entered, release := make(chan struct{}), make(chan struct{})
	var firstClock, releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	auth.now = func() time.Time {
		firstClock.Do(func() {
			close(entered)
			<-release
		})
		return base
	}
	type snapshotResult struct {
		signed string
		err    error
	}
	type locationResult struct {
		location Location
		err      error
	}
	created := make(chan snapshotResult, 1)
	go func() {
		signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits())
		created <- snapshotResult{signed, err}
	}()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("snapshot did not enter its transaction")
	}
	started, changed := make(chan struct{}), make(chan locationResult, 1)
	go func() {
		close(started)
		value, err := locations.Create(t.Context(), token, "snapshot-concurrent-write", 0, LocationCreate{Code: "SNAPSHOT-CONCURRENT-LATER", Name: "Later"})
		changed <- locationResult{value, err}
	}()
	<-started
	select {
	case result := <-changed:
		t.Fatal("mutation passed the active snapshot transaction", result.err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	var snapshot snapshotResult
	select {
	case snapshot = <-created:
	case <-t.Context().Done():
		t.Fatal("snapshot did not finish")
	}
	if snapshot.err != nil || snapshot.signed == "" {
		t.Fatal("snapshot failed during serialized mutation", snapshot.err)
	}
	var mutation locationResult
	select {
	case mutation = <-changed:
	case <-t.Context().Done():
		t.Fatal("waiting mutation did not finish")
	}
	if mutation.err != nil {
		t.Fatal("serialized mutation failed", mutation.err)
	}
	page, err := auth.readSyncSnapshotPage(t.Context(), token, snapshot.signed, testSnapshotBuildLimits().Page)
	if err != nil || !page.Complete || len(page.Records) != 1 || page.Records[0].EntityID != first.ID || page.DeltaCursor == "" {
		t.Fatal("snapshot included a later mutation or missed its earlier source", page, err)
	}
	delta, err := auth.readSyncDeltaPage(t.Context(), token, page.DeltaCursor, testSnapshotBuildLimits().Page)
	if err != nil || len(delta.Changes) != 1 || delta.Changes[0].Record.EntityID != mutation.location.ID {
		t.Fatal("serialized later mutation was not available from the watermark", delta, err)
	}
}

func TestCreateSyncSnapshotDoesNotAuthorizeUnknownProofs(t *testing.T) {
	s, _, auth, token := locationFixture(t)
	execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'unknown-proof',server_instance_id,dataset_epoch,1,0,'2026-11-27T00:00:00.000000000Z','2026-11-27T00:15:00.000000000Z','ready' FROM sync_state`)
	addSnapshotMetadataRow(t, s, "unknown-proof", 0, "location", "unknown", `{}`)
	execSQL(t, s.db, "INSERT INTO sync_snapshot_row_proofs VALUES('unknown-proof',0,zeroblob(32))")
	before := domainState(t, s)
	if signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); !errors.Is(err, ErrDomainState) || signed != "" {
		t.Fatal("an unknown proof acquired signer authority", err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshots") != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_rows") != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_row_proofs") != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_seals") != 0 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_signer") != 0 {
		t.Fatal("failed pin changed unknown retained snapshot state")
	}
}

func TestCreateSyncSnapshotRequiresCompletedSessionAndContext(t *testing.T) {
	s, _, auth, token := locationFixture(t)
	before := domainState(t, s)
	if signed, err := auth.createSyncSnapshot(t.Context(), "not-a-token", testSnapshotBuildLimits()); !errors.Is(err, ErrAuthentication) || signed != "" {
		t.Fatal("an invalid session created a snapshot", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if signed, err := auth.createSyncSnapshot(ctx, token, testSnapshotBuildLimits()); !errors.Is(err, context.Canceled) || signed != "" {
		t.Fatal("a canceled context created a snapshot", err)
	}
	if signed, err := auth.createSyncSnapshot(nil, token, testSnapshotBuildLimits()); !errors.Is(err, ErrDomainInput) || signed != "" {
		t.Fatal("a nil context created a snapshot", err)
	}
	var missing *Auth
	if signed, err := missing.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); !errors.Is(err, ErrDomainInput) || signed != "" {
		t.Fatal("a nil auth created a snapshot", err)
	}
	requireNoSnapshotProducerWrites(t, s, before)
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	incomplete := domainState(t, s)
	if signed, err := auth.createSyncSnapshot(t.Context(), token, testSnapshotBuildLimits()); !errors.Is(err, ErrPasswordChangeRequired) || signed != "" {
		t.Fatal("an incomplete session created a snapshot", err)
	}
	requireNoSnapshotProducerWrites(t, s, incomplete)
}
