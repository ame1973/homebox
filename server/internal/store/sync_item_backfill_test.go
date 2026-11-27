package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestSyncItemBackfillPublishesRetainedSourceAndReplaysAfterRemoval(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Legacy item", Description: "Exact retained description"})
	original := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	originalSeq := scalar[int64](t, s.db, "SELECT MAX(seq) FROM sync_changes WHERE entity_type='item' AND entity_id=?", item.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	_, grant := issueGrant(t, auth, token, "reauth-item-backfill")
	before := domainState(t, s)
	request := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
	ack, err := auth.backfillSyncItem(t.Context(), token, grant, "item-backfill-original", request)
	if err != nil || !ack.OK || ack.Revision != item.Revision+1 {
		t.Fatal("missing Item projection was not backfilled", ack, err)
	}
	current := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	seq := scalar[int64](t, s.db, "SELECT MAX(seq) FROM sync_changes WHERE entity_type='item' AND entity_id=?", item.ID)
	if current != original || seq <= originalSeq || scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != current ||
		scalar[int64](t, s.db, "SELECT entity_revision FROM sync_changes WHERE seq=?", seq) != ack.Revision ||
		scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", originalSeq) != original {
		t.Fatal("backfill changed source or historical bytes, or failed to freeze the current payload")
	}
	after := domainState(t, s)
	for _, table := range []string{"items", "item_units", "stock_balances", "purchases", "purchase_lines", "inventory_events", "ai_review_entries", "ocr_results", "search_documents", "unit_search_documents"} {
		if before[table] != after[table] {
			t.Fatal("Item projection backfill changed source data", table)
		}
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("the reauthentication grant was not consumed")
	}
	for _, content := range after {
		if strings.Contains(content, grant) {
			t.Fatal("the raw reauthentication grant was persisted")
		}
	}
	withQueryOnlySearchTx(t, s, func(tx *sql.Tx) {
		if err := validateCurrentProjectionSource(t.Context(), tx, "item", item.ID, ack.Revision, []byte(current)); err != nil {
			t.Fatal("backfilled Item does not match current source", err)
		}
		if _, err := verifySyncCurrentCoverage(t.Context(), tx); err != nil {
			t.Fatal("backfilled Item still leaves this fixture uncovered", err)
		}
	})
	changed := request
	changed.ItemRevision = ack.Revision
	if conflict, err := auth.backfillSyncItem(t.Context(), token, "", "item-backfill-original", changed); !errors.Is(err, ErrIdempotencyConflict) || conflict != (ActionAck{}) {
		t.Fatal("changed original proof reused the backfill key", conflict, err)
	}
	if _, err = catalog.Delete(t.Context(), token, "delete-backfilled-item", item.ID, ack.Revision); err != nil {
		t.Fatal(err)
	}
	replay, err := auth.backfillSyncItem(t.Context(), token, "", "item-backfill-original", request)
	if err != nil || !reflect.DeepEqual(replay, ack) {
		t.Fatal("original-key replay required removed source or another grant", replay, err)
	}
	status, err := auth.ReadSyncStatus(t.Context(), token)
	if err != nil || status.BootstrapReady || status.RetentionEnabled {
		t.Fatal("one Item backfill enabled public synchronization", err)
	}
}

func TestSyncItemBackfillKeepsAlreadyValidCurrentBytes(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Already materialized"})
	payload := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, []byte(payload), "", "  "); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=? WHERE entity_type='item' AND entity_id=?", formatted.String(), item.ID)
	_, grant := issueGrant(t, auth, token, "reauth-existing-item-backfill")
	before := domainState(t, s)
	ack, err := auth.backfillSyncItem(t.Context(), token, grant, "existing-item-backfill", syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision})
	if err != nil || !ack.OK || ack.Revision != item.Revision {
		t.Fatal("valid existing current did not remain a no-op", ack, err)
	}
	after := domainState(t, s)
	for _, table := range []string{"items", "projection_revisions", "current_projections", "sync_changes", "data_revision"} {
		if before[table] != after[table] {
			t.Fatal("valid existing Item was republished or reformatted", table)
		}
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("the no-op failed to consume its explicit review grant")
	}
}

func TestSyncItemBackfillRejectsInvalidSourceAndRevisionHistory(t *testing.T) {
	for _, target := range []string{"missing current grant", "stale Item proof", "invalid current", "missing counter", "newer change", "newer snapshot"} {
		t.Run(target, func(t *testing.T) {
			s, catalog, auth, token := catalogFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Item proof"})
			_, grant := issueGrant(t, auth, token, "reauth-item-proof")
			request := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
			want := error(ErrDomainState)
			switch target {
			case "missing current grant":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
				grant, want = "", ErrReauthRequired
			case "stale Item proof":
				request.ItemRevision, want = item.Revision+1, ErrRevisionConflict
			case "invalid current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','Changed cache') WHERE entity_type='item' AND entity_id=?", item.ID)
			case "missing counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item' AND entity_id=?", item.ID)
			case "newer change":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES('item',?,'delete',?,NULL,'2026-11-27T00:00:00Z')`, item.ID, item.Revision+1)
			case "newer snapshot":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'item-history',server_instance_id,dataset_epoch,1,0,'2026-11-27T00:00:00Z','2026-11-27T00:15:00Z','ready' FROM sync_state`)
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES('item-history',0,'item',?,?,'{}')`, item.ID, item.Revision+1)
			}
			before := domainState(t, s)
			if ack, err := auth.backfillSyncItem(t.Context(), token, grant, "reject-item-backfill", request); !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("invalid source or revision history was accepted", target, ack, err)
			}
			requireDomainState(t, s, before)
			if grant != "" && scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed backfill consumed the grant")
			}
		})
	}
}

func TestSyncItemBackfillRollsBackLateTriggeredChanges(t *testing.T) {
	for _, target := range []string{"source", "current", "frozen", "missing frozen", "duplicate frozen", "frozen timestamp", "frozen tombstone", "grant", "session", "snapshot signer", "ignored current", "ignored frozen"} {
		t.Run(target, func(t *testing.T) {
			s, catalog, auth, token := catalogFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Backfill trigger owner"})
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
			_, grant := issueGrant(t, auth, token, "reauth-item-trigger")
			statement, timing := "", "AFTER UPDATE OF last_seen_at ON sessions"
			want := error(ErrDomainState)
			switch target {
			case "source":
				statement = "UPDATE items SET name='Changed after publication' WHERE id='" + item.ID + "'"
			case "current":
				statement = "UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','Changed current') WHERE entity_type='item' AND entity_id='" + item.ID + "'"
			case "frozen":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				statement = "UPDATE sync_changes SET projection_json=json_set(projection_json,'$.name','Changed frozen') WHERE entity_type='item' AND entity_id='" + item.ID + "' AND entity_revision=2"
			case "missing frozen":
				statement = "DELETE FROM sync_changes WHERE entity_type='item' AND entity_id='" + item.ID + "' AND entity_revision=2"
			case "duplicate frozen":
				statement = "INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) SELECT entity_type,entity_id,operation,entity_revision,projection_json,created_at FROM sync_changes WHERE entity_type='item' AND entity_id='" + item.ID + "' AND entity_revision=2"
			case "frozen timestamp":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				statement = "UPDATE sync_changes SET created_at='2000-01-01T00:00:00Z' WHERE entity_type='item' AND entity_id='" + item.ID + "' AND entity_revision=2"
			case "frozen tombstone":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				statement = "UPDATE sync_changes SET operation='delete',projection_json=NULL WHERE entity_type='item' AND entity_id='" + item.ID + "' AND entity_revision=2"
			case "grant":
				statement, want = "UPDATE auth_reauth_grants SET consumed_at=NULL WHERE token_hash='"+authDigest(grant)+"'", ErrAuthState
			case "session":
				statement, want = "UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z'", ErrAuthentication
			case "snapshot signer":
				proof := hex.EncodeToString(syncSnapshotSignerProof(auth.serverSecret))
				statement, want = "INSERT INTO sync_snapshot_signer VALUES(1,X'"+proof+"')", ErrAuthState
			case "ignored current":
				timing = "BEFORE INSERT ON current_projections WHEN NEW.entity_type='item'"
				statement = "SELECT RAISE(IGNORE)"
			case "ignored frozen":
				timing = "BEFORE INSERT ON sync_changes WHEN NEW.entity_type='item'"
				statement = "SELECT RAISE(IGNORE)"
			}
			execSQL(t, s.db, "CREATE TRIGGER item_backfill_test "+timing+" BEGIN "+statement+"; END")
			before := domainState(t, s)
			ack, err := auth.backfillSyncItem(t.Context(), token, grant, "late-item-backfill", syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision})
			if !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("late trigger returned a successful Item backfill", target, ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 ||
				scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_signer") != 0 {
				t.Fatal("failed backfill retained grant or signer changes")
			}
		})
	}
}

func TestSyncItemBackfillSerializesCompetingOriginalProofs(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Concurrent Item backfill"})
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	_, firstGrant := issueGrant(t, auth, token, "reauth-item-concurrent-first")
	_, secondGrant := issueGrant(t, auth, token, "reauth-item-concurrent-second")
	request := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
	type result struct {
		ack ActionAck
		err error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, attempt := range []struct{ grant, key string }{{firstGrant, "item-concurrent-first"}, {secondGrant, "item-concurrent-second"}} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			ack, err := auth.backfillSyncItem(t.Context(), token, attempt.grant, attempt.key, request)
			results <- result{ack, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	successes, conflicts := 0, 0
	for value := range results {
		switch {
		case value.err == nil && value.ack.OK && value.ack.Revision == item.Revision+1:
			successes++
		case errors.Is(value.err, ErrRevisionConflict) && value.ack == (ActionAck{}):
			conflicts++
		default:
			t.Fatal("concurrent backfills did not serialize", value)
		}
	}
	if successes != 1 || conflicts != 1 || scalar[int](t, s.db, "SELECT COUNT(*) FROM auth_reauth_grants WHERE consumed_at IS NOT NULL") != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='item' AND entity_id=? AND entity_revision=?", item.ID, item.Revision+1) != 1 {
		t.Fatal("competing Item proofs produced multiple results or consumed both grants")
	}
}

func TestSyncItemBackfillWithholdsFailedCommitAndInvalidCategory(t *testing.T) {
	t.Run("deferred commit", func(t *testing.T) {
		s, catalog, auth, token := catalogFixture(t)
		item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Commit-failure Item"})
		execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
		_, grant := issueGrant(t, auth, token, "reauth-item-failed-commit")
		execSQL(t, s.db, "CREATE TABLE item_backfill_commit_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT")
		execSQL(t, s.db, "CREATE TRIGGER item_backfill_commit_failure AFTER INSERT ON mutation_events WHEN NEW.operation='internal_sync_item_backfill' BEGIN INSERT INTO item_backfill_commit_guard VALUES('missing'); END")
		before := domainState(t, s)
		ack, err := auth.backfillSyncItem(t.Context(), token, grant, "item-failed-commit", syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision})
		if err == nil || ack != (ActionAck{}) {
			t.Fatal("failed commit returned an Item acknowledgement", ack, err)
		}
		requireDomainState(t, s, before)
		if scalar[int](t, s.db, "SELECT COUNT(*) FROM item_backfill_commit_guard") != 0 ||
			scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
			t.Fatal("failed commit retained a deferred write or consumed its grant")
		}
	})
	t.Run("missing Category projection", func(t *testing.T) {
		s, catalog, auth, token := catalogFixture(t)
		taxonomy, err := NewTaxonomy(auth)
		if err != nil {
			t.Fatal(err)
		}
		category := createCategory(t, taxonomy, token, "Item backfill category", nil)
		item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Category Item", CategoryID: &category.ID})
		execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
		execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", category.ID)
		_, grant := issueGrant(t, auth, token, "reauth-item-category")
		before := domainState(t, s)
		ack, err := auth.backfillSyncItem(t.Context(), token, grant, "item-category-missing", syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision})
		if !errors.Is(err, errSyncTaxonomyUncovered) || ack != (ActionAck{}) {
			t.Fatal("missing Category projection returned a backfill", ack, err)
		}
		requireDomainState(t, s, before)
	})
}

func TestSyncItemBackfillPreservesRetainedNULAndMaximumWidthIDs(t *testing.T) {
	s, _, auth, token := catalogFixture(t)
	ids := []string{"legacy/item-家\x00😀", strings.Repeat("😀", 128)}
	seedSyncItemCoverage(t, s, ids)
	for _, id := range ids {
		execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", id)
		item, err := loadItem(t.Context(), s.db, id)
		if err != nil {
			t.Fatal(err)
		}
		_, grant := issueGrant(t, auth, token, "reauth-item-exact-"+authDigest(id))
		ack, err := auth.backfillSyncItem(t.Context(), token, grant, "backfill-item-exact-"+authDigest(id), syncItemBackfillRequest{ItemID: id, ItemRevision: item.Revision})
		if err != nil || !ack.OK || ack.Revision != item.Revision+1 {
			t.Fatal("retained exact Item identity failed backfill", err)
		}
		payload := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='item' AND entity_id=?", id)
		var projected ItemData
		if err = json.Unmarshal([]byte(payload), &projected); err != nil || projected.ID != id {
			t.Fatal("backfill altered exact retained Item identity", err)
		}
	}
}

func TestSyncItemBackfillRequiresOneSessionBoundGrant(t *testing.T) {
	s, auth, now, _, token := completedAuthFixture(t)
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Item grant owner"})
	request := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
	_, grant := issueGrant(t, auth, token, "reauth-item-session")
	_, otherSession := login(t, auth)
	if ack, err := auth.backfillSyncItem(t.Context(), otherSession, grant, "item-wrong-session", request); !errors.Is(err, ErrReauthRequired) || ack != (ActionAck{}) {
		t.Fatal("a different session consumed the Item grant", ack, err)
	}
	ack, err := auth.backfillSyncItem(t.Context(), token, grant, "item-session-original", request)
	if err != nil || !ack.OK {
		t.Fatal("the original session could not consume its Item grant", err)
	}
	if repeated, err := auth.backfillSyncItem(t.Context(), token, grant, "item-session-new-key", request); !errors.Is(err, ErrReauthRequired) || repeated != (ActionAck{}) {
		t.Fatal("a consumed Item grant authorized another command", repeated, err)
	}
	if replay, err := auth.backfillSyncItem(t.Context(), otherSession, "", "item-session-original", request); err != nil || replay != ack {
		t.Fatal("a fresh session could not reconcile the original Item receipt", replay, err)
	}
	_, expired := issueGrant(t, auth, token, "reauth-item-expiry")
	*now = now.Add(reauthLifetime)
	before := domainState(t, s)
	if result, err := auth.backfillSyncItem(t.Context(), token, expired, "item-expired-grant", request); !errors.Is(err, ErrReauthRequired) || result != (ActionAck{}) {
		t.Fatal("an expired grant authorized Item backfill", result, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(expired)) != 1 {
		t.Fatal("expired Item grant was consumed")
	}
}

func TestSyncItemBackfillRejectsSourceChangesDuringGrantConsumption(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing-%t", missing), func(t *testing.T) {
			s, catalog, auth, token := catalogFixture(t)
			item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Reviewed Item"})
			if missing {
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
			}
			_, grant := issueGrant(t, auth, token, "reauth-item-consumption")
			execSQL(t, s.db, `CREATE TRIGGER change_item_during_grant AFTER UPDATE OF consumed_at ON auth_reauth_grants BEGIN
 UPDATE items SET name='Changed during grant'; END`)
			before := domainState(t, s)
			ack, err := auth.backfillSyncItem(t.Context(), token, grant, "item-changed-during-grant", syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision})
			if !errors.Is(err, ErrDomainState) || ack != (ActionAck{}) {
				t.Fatal("Item changed during grant consumption was accepted", ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed Item source verification consumed the grant")
			}
		})
	}
}

func TestSyncItemBackfillRejectsInvalidContextAndRequests(t *testing.T) {
	s, catalog, auth, token := catalogFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Invalid backfill input"})
	before := domainState(t, s)
	for _, test := range []struct {
		request syncItemBackfillRequest
		want    error
	}{
		{syncItemBackfillRequest{}, ErrDomainInput},
		{syncItemBackfillRequest{ItemID: strings.Repeat("x", 129), ItemRevision: 1}, ErrDomainInput},
		{syncItemBackfillRequest{ItemID: item.ID, ItemRevision: 0}, ErrPreconditionRequired},
	} {
		if ack, err := auth.backfillSyncItem(t.Context(), token, "", "item-invalid-request", test.request); !errors.Is(err, test.want) || ack != (ActionAck{}) {
			t.Fatal("invalid Item backfill input was accepted", err)
		}
	}
	request := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ack, err := auth.backfillSyncItem(ctx, token, "", "item-canceled-request", request); !errors.Is(err, context.Canceled) || ack != (ActionAck{}) {
		t.Fatal("canceled Item backfill returned a result", err)
	}
	if ack, err := auth.backfillSyncItem(nil, token, "", "item-nil-context", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("nil context returned a result", err)
	}
	var absent *Auth
	if ack, err := absent.backfillSyncItem(t.Context(), token, "", "item-nil-auth", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("nil auth returned a result", err)
	}
	withQueryOnlySearchTx(t, s, func(tx *sql.Tx) {
		value, present, err := readSyncBackfillCurrent(t.Context(), tx, "item;DROP TABLE items", item.ID)
		if !errors.Is(err, ErrDomainState) || present || value != (syncBackfillCurrent{}) {
			t.Fatal("an unsupported current projection kind was accepted", value, present, err)
		}
	})
	requireDomainState(t, s, before)
}
