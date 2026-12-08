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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func syncCategoryBackfillFixture(t *testing.T) (*Store, *Taxonomy, *Auth, string, []ReviewCategoryProof) {
	t.Helper()
	s, taxonomy, auth, token := taxonomyFixture(t)
	root := createCategory(t, taxonomy, token, "Backfill root", nil)
	middle := createCategory(t, taxonomy, token, "Backfill middle", &root.ID)
	leaf := createCategory(t, taxonomy, token, "Backfill leaf", &middle.ID)
	return s, taxonomy, auth, token, reviewedCategoryPath(t, taxonomy, token, leaf.ID, middle.ID, root.ID)
}

func TestSyncCategoryBackfillMaterializesReviewedPathAndUnblocksItem(t *testing.T) {
	s, taxonomy, auth, token, proof := syncCategoryBackfillFixture(t)
	catalog, err := NewCatalog(auth)
	if err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Categorized retained Item", CategoryID: &proof[0].ID})
	proof = reviewedCategoryPath(t, taxonomy, token, proof[0].ID, proof[1].ID, proof[2].ID)
	old := make(map[string]string)
	for _, part := range proof {
		old[part.ID] = scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE entity_type='category' AND entity_id=? ORDER BY seq DESC LIMIT 1", part.ID)
	}
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id IN (?,?)", proof[0].ID, proof[2].ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", item.ID)
	_, itemGrant := issueGrant(t, auth, token, "category-item-grant")
	itemRequest := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
	if ack, err := auth.backfillSyncItem(t.Context(), token, itemGrant, "category-item-before", itemRequest); !errors.Is(err, errSyncTaxonomyUncovered) || ack != (ActionAck{}) {
		t.Fatal("Item backfill did not fail closed on missing category", ack, err)
	}
	_, grant := issueGrant(t, auth, token, "category-backfill-grant")
	before := domainState(t, s)
	request := syncCategoryBackfillRequest{Path: proof}
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-backfill-key", request)
	if err != nil || !ack.OK || ack.Revision != proof[0].Revision+1 {
		t.Fatal("reviewed category path was not materialized", ack, err)
	}
	for _, part := range proof {
		actual := getCategory(t, taxonomy, token, part.ID)
		if actual.Revision != part.Revision+1 || actual.Name != part.Name {
			t.Fatal("path aggregate did not advance once", actual)
		}
		if current := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='category' AND entity_id=?", part.ID); current != old[part.ID] ||
			scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE entity_type='category' AND entity_id=? AND entity_revision=?", part.ID, actual.Revision) != current ||
			scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE entity_type='category' AND entity_id=? AND entity_revision=?", part.ID, part.Revision) != old[part.ID] {
			t.Fatal("backfill changed source or historical bytes", part.ID)
		}
	}
	after := domainState(t, s)
	for _, table := range []string{"categories", "items", "item_units", "item_tags", "tags", "stock_balances", "search_documents", "unit_search_documents", "inventory_events"} {
		if before[table] != after[table] {
			t.Fatal("category projection backfill changed domain source", table)
		}
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("reviewed backfill did not consume its session-bound grant")
	}
	for _, content := range after {
		if strings.Contains(content, grant) {
			t.Fatal("raw reauthentication grant was persisted")
		}
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM security_audit WHERE instr(details_json,?)>0", grant) != 0 {
		t.Fatal("raw reauthentication grant appeared in security audit details")
	}
	itemAck, err := auth.backfillSyncItem(t.Context(), token, itemGrant, "category-item-after", itemRequest)
	if err != nil || !itemAck.OK || itemAck.Revision != item.Revision+1 {
		t.Fatal("reviewed category did not unblock the Item projection", itemAck, err)
	}
	withQueryOnlySearchTx(t, s, func(tx *sql.Tx) {
		if _, err := verifySyncCurrentCoverage(t.Context(), tx); err != nil {
			t.Fatal("materialized path did not restore current fixture coverage", err)
		}
	})
	if _, err = catalog.Delete(t.Context(), token, "category-backfill-remove-item", item.ID, itemAck.Revision); err != nil {
		t.Fatal(err)
	}
	for _, part := range proof {
		current := getCategory(t, taxonomy, token, part.ID)
		if _, err := taxonomy.DeleteCategory(t.Context(), token, "category-backfill-remove-"+part.ID, part.ID, current.Revision); err != nil {
			t.Fatal(err)
		}
	}
	replayed, err := auth.backfillSyncCategory(t.Context(), token, "", "category-backfill-key", request)
	if err != nil || replayed != ack {
		t.Fatal("original key could not reconcile after source removal", replayed, err)
	}
	changed := syncCategoryBackfillRequest{Path: slices.Clone(proof)}
	changed.Path[0].Name += " changed"
	if result, err := auth.backfillSyncCategory(t.Context(), token, "", "category-backfill-key", changed); !errors.Is(err, ErrIdempotencyConflict) || result != (ActionAck{}) {
		t.Fatal("changed proof reused the original key", result, err)
	}
	if status, err := auth.ReadSyncStatus(t.Context(), token); err != nil || status.BootstrapReady || status.RetentionEnabled {
		t.Fatal("a category path backfill enabled public synchronization", err)
	}
}

func TestSyncCategoryBackfillPreservesValidPathBytesOnNoOp(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	for _, part := range proof {
		payload := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='category' AND entity_id=?", part.ID)
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, []byte(payload), "", "  "); err != nil {
			t.Fatal(err)
		}
		execSQL(t, s.db, "UPDATE current_projections SET payload_json=? WHERE entity_type='category' AND entity_id=?", formatted.String(), part.ID)
	}
	_, grant := issueGrant(t, auth, token, "category-noop-grant")
	before := domainState(t, s)
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-backfill-noop", syncCategoryBackfillRequest{Path: proof})
	if err != nil || !ack.OK || ack.Revision != proof[0].Revision {
		t.Fatal("covered path did not remain an explicit no-op", ack, err)
	}
	after := domainState(t, s)
	for _, table := range []string{"categories", "projection_revisions", "current_projections", "sync_changes", "data_revision"} {
		if before[table] != after[table] {
			t.Fatal("covered path was republished or reformatted", table)
		}
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("explicit no-op did not consume its grant")
	}
}

func TestSyncCategoryBackfillRejectsInvalidSourcesAndHistory(t *testing.T) {
	for _, damage := range []string{"missing grant", "stale name", "stale revision", "short path", "short path with corrupt outside source", "different parent", "cycle", "invalid name", "invalid current", "missing counter", "newer change", "newer snapshot", "overflow", "catalog missing", "catalog negative", "catalog overflow", "watermark overflow"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof := syncCategoryBackfillFixture(t)
			_, grant := issueGrant(t, auth, token, "category-reject-grant")
			request := syncCategoryBackfillRequest{Path: slices.Clone(proof)}
			want := error(ErrDomainState)
			switch damage {
			case "missing grant":
				grant, want = "", ErrReauthRequired
			case "stale name":
				request.Path[1].Name += " changed"
				want = ErrRevisionConflict
			case "stale revision":
				request.Path[0].Revision++
				want = ErrRevisionConflict
			case "short path":
				request.Path = request.Path[:2]
				want = ErrRevisionConflict
			case "short path with corrupt outside source":
				request.Path = request.Path[:2]
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[2].ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='category' AND entity_id=?", proof[2].ID)
				want = ErrRevisionConflict
			case "different parent":
				execSQL(t, s.db, "UPDATE categories SET parent_id=? WHERE id=?", proof[2].ID, proof[0].ID)
				execSQL(t, s.db, "UPDATE current_projections SET payload_json=json_set(payload_json,'$.parent_id',?) WHERE entity_type='category' AND entity_id=?", proof[2].ID, proof[0].ID)
				want = ErrRevisionConflict
			case "cycle":
				execSQL(t, s.db, "UPDATE categories SET parent_id=? WHERE id=?", proof[0].ID, proof[2].ID)
			case "invalid name":
				execSQL(t, s.db, "UPDATE categories SET name=CAST(X'FF' AS TEXT) WHERE id=?", proof[1].ID)
			case "invalid current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','wrong') WHERE entity_type='category' AND entity_id=?", proof[1].ID)
			case "missing counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[1].ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='category' AND entity_id=?", proof[1].ID)
			case "newer change":
				execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) VALUES('category',?,'delete',?,NULL,'2026-12-08T00:00:00Z')`, proof[1].ID, proof[1].Revision+1)
			case "newer snapshot":
				execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'category-newer',server_instance_id,dataset_epoch,1,0,'2026-12-08T00:00:00Z','2026-12-08T00:15:00Z','ready' FROM sync_state`)
				execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json) VALUES('category-newer',0,'category',?,?,'{}')`, proof[1].ID, proof[1].Revision+1)
			case "overflow":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
				execSQL(t, s.db, "UPDATE projection_revisions SET revision=? WHERE entity_type='category' AND entity_id=?", maxSafeInteger, proof[0].ID)
				request.Path[0].Revision, want = maxSafeInteger, ErrRevisionOverflow
			case "catalog missing":
				execSQL(t, s.db, "DELETE FROM data_revision WHERE scope='catalog'")
			case "catalog negative":
				execSQL(t, s.db, "UPDATE data_revision SET revision=-1 WHERE scope='catalog'")
			case "catalog overflow":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
				execSQL(t, s.db, "UPDATE data_revision SET revision=? WHERE scope='catalog'", maxSafeInteger)
				want = ErrRevisionOverflow
			case "watermark overflow":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
				execSQL(t, s.db, "UPDATE sqlite_sequence SET seq=? WHERE name='sync_changes'", maxSafeInteger)
				want = ErrRevisionOverflow
			}
			before := domainState(t, s)
			ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-invalid-source", request)
			if !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("invalid category source or proof was accepted", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if grant != "" && scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed category backfill consumed a grant")
			}
		})
	}
}

func TestSyncCategoryBackfillRollsBackLateWrites(t *testing.T) {
	for _, damage := range []string{"leaf source", "ancestor source", "path", "extended path", "current", "missing current", "counter", "frozen", "frozen timestamp", "frozen tombstone", "missing frozen", "duplicate frozen", "extra change", "catalog revision", "dataset instance", "retention floor", "grant", "session", "receipt signer", "search signer", "snapshot signer", "ignored current", "ignored frozen", "deferred commit"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof := syncCategoryBackfillFixture(t)
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
			_, grant := issueGrant(t, auth, token, "category-late-grant")
			statement, timing, want := "", "AFTER UPDATE OF last_seen_at ON sessions", error(ErrDomainState)
			switch damage {
			case "leaf source":
				statement = "UPDATE categories SET name='Changed leaf' WHERE id='" + proof[0].ID + "'"
			case "ancestor source":
				statement = "UPDATE categories SET name='Changed ancestor' WHERE id='" + proof[2].ID + "'"
			case "path":
				statement = "UPDATE categories SET parent_id=NULL WHERE id='" + proof[0].ID + "'"
			case "extended path":
				execSQL(t, s.db, "INSERT INTO categories(id,name) VALUES('outside-category','Outside')")
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('category','outside-category',1)")
				statement = "UPDATE categories SET parent_id='outside-category' WHERE id='" + proof[2].ID + "'; " +
					"UPDATE current_projections SET payload_json=json_set(payload_json,'$.parent_id','outside-category') WHERE entity_type='category' AND entity_id='" + proof[2].ID + "'"
			case "current":
				statement = "UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','Changed current') WHERE entity_type='category' AND entity_id='" + proof[2].ID + "'"
			case "missing current":
				statement = "DELETE FROM current_projections WHERE entity_type='category' AND entity_id='" + proof[1].ID + "'"
			case "counter":
				statement = "UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='category' AND entity_id='" + proof[1].ID + "'"
			case "frozen":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				statement = fmt.Sprintf("UPDATE sync_changes SET projection_json=json_set(projection_json,'$.name','Changed frozen') WHERE entity_type='category' AND entity_id='%s' AND entity_revision=%d", proof[1].ID, proof[1].Revision+1)
			case "frozen timestamp":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				statement = fmt.Sprintf("UPDATE sync_changes SET created_at='2000-01-01T00:00:00Z' WHERE entity_type='category' AND entity_id='%s' AND entity_revision=%d", proof[1].ID, proof[1].Revision+1)
			case "frozen tombstone":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				statement = fmt.Sprintf("UPDATE sync_changes SET operation='delete',projection_json=NULL WHERE entity_type='category' AND entity_id='%s' AND entity_revision=%d", proof[1].ID, proof[1].Revision+1)
			case "missing frozen":
				statement = fmt.Sprintf("DELETE FROM sync_changes WHERE entity_type='category' AND entity_id='%s' AND entity_revision=%d", proof[1].ID, proof[1].Revision+1)
			case "duplicate frozen":
				statement = fmt.Sprintf("INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) SELECT entity_type,entity_id,operation,entity_revision,projection_json,created_at FROM sync_changes WHERE entity_type='category' AND entity_id='%s' AND entity_revision=%d", proof[1].ID, proof[1].Revision+1)
			case "extra change":
				statement = `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) VALUES('tag','unexpected','delete',1,NULL,'2026-12-08T00:00:00Z')`
			case "catalog revision":
				statement = "UPDATE data_revision SET revision=revision-1 WHERE scope='catalog'"
			case "dataset instance":
				statement = "UPDATE sync_state SET server_instance_id='0123456789abcdef0123456789abcdef' WHERE singleton=1"
			case "retention floor":
				statement = "UPDATE sync_state SET min_retained_seq=1 WHERE singleton=1"
			case "grant":
				statement, want = "UPDATE auth_reauth_grants SET consumed_at=NULL WHERE token_hash='"+authDigest(grant)+"'", ErrAuthState
			case "session":
				statement, want = "UPDATE sessions SET revoked_at='2000-01-01T00:00:00Z'", ErrAuthentication
			case "receipt signer":
				statement, want = "INSERT INTO auth_keyed_receipt_secret VALUES(1,X'"+hex.EncodeToString(keyedReceiptSecretProof(auth.serverSecret))+"')", ErrAuthState
			case "search signer":
				statement, want = "INSERT INTO sync_search_signer VALUES(1,X'"+hex.EncodeToString(syncSearchSignerProof(auth.serverSecret))+"')", ErrAuthState
			case "snapshot signer":
				statement, want = "INSERT INTO sync_snapshot_signer VALUES(1,X'"+hex.EncodeToString(syncSnapshotSignerProof(auth.serverSecret))+"')", ErrAuthState
			case "ignored current":
				timing, statement = "BEFORE INSERT ON current_projections WHEN NEW.entity_type='category'", "SELECT RAISE(IGNORE)"
			case "ignored frozen":
				timing, statement = "BEFORE INSERT ON sync_changes WHEN NEW.entity_type='category'", "SELECT RAISE(IGNORE)"
			case "deferred commit":
				execSQL(t, s.db, `CREATE TABLE category_backfill_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT`)
				timing, statement, want = "AFTER INSERT ON mutation_events WHEN NEW.operation='internal_sync_category_backfill'", "INSERT INTO category_backfill_guard VALUES('missing')", nil
			}
			execSQL(t, s.db, "CREATE TRIGGER category_backfill_failure "+timing+" BEGIN "+statement+"; END")
			before := domainState(t, s)
			ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-late-backfill", syncCategoryBackfillRequest{Path: proof})
			if err == nil || want != nil && !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("late damage returned a category acknowledgement", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed category backfill consumed its grant")
			}
			if damage == "deferred commit" && scalar[int](t, s.db, "SELECT COUNT(*) FROM category_backfill_guard") != 0 {
				t.Fatal("failed commit retained the deferred guard row")
			}
		})
	}
}

func TestSyncCategoryBackfillRollsBackNoOpAfterLateWrites(t *testing.T) {
	for _, damage := range []string{"source", "current", "catalog revision", "extra change", "grant"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof := syncCategoryBackfillFixture(t)
			_, grant := issueGrant(t, auth, token, "category-noop-late-grant")
			statement, want := "", error(ErrDomainState)
			switch damage {
			case "source":
				statement = "UPDATE categories SET name='Changed after no-op' WHERE id='" + proof[1].ID + "'"
			case "current":
				statement = "UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','Changed current') WHERE entity_type='category' AND entity_id='" + proof[0].ID + "'"
			case "catalog revision":
				statement = "UPDATE data_revision SET revision=revision+1 WHERE scope='catalog'"
			case "extra change":
				statement = `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) VALUES('tag','unexpected','delete',1,NULL,'2026-12-08T00:00:00Z')`
			case "grant":
				statement, want = "UPDATE auth_reauth_grants SET consumed_at=NULL WHERE token_hash='"+authDigest(grant)+"'", ErrAuthState
			}
			execSQL(t, s.db, "CREATE TRIGGER category_noop_failure AFTER UPDATE OF last_seen_at ON sessions BEGIN "+statement+"; END")
			before := domainState(t, s)
			ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-noop-late", syncCategoryBackfillRequest{Path: proof})
			if !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("changed no-op returned an acknowledgement", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed no-op consumed its grant")
			}
		})
	}
}

func TestSyncCategoryBackfillRejectsSourceChangesDuringGrantConsumption(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing-%t", missing), func(t *testing.T) {
			s, _, auth, token, proof := syncCategoryBackfillFixture(t)
			if missing {
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
			}
			_, grant := issueGrant(t, auth, token, "category-grant-change")
			execSQL(t, s.db, `CREATE TRIGGER category_grant_change AFTER UPDATE OF consumed_at ON auth_reauth_grants BEGIN UPDATE categories SET name='Changed during reauthentication' WHERE id='`+proof[2].ID+`'; END`)
			before := domainState(t, s)
			ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-source-during-grant", syncCategoryBackfillRequest{Path: proof})
			if !errors.Is(err, ErrDomainState) || ack != (ActionAck{}) {
				t.Fatal("source changed while consuming the grant", ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed source recheck consumed its grant")
			}
		})
	}
}

func TestSyncCategoryBackfillSnapshotsCallerProof(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
	_, grant := issueGrant(t, auth, token, "category-snapshot-grant")
	original := slices.Clone(proof)
	request := syncCategoryBackfillRequest{Path: proof}
	clock := auth.now
	auth.now = func() time.Time {
		proof[0].Name = "Mutated caller proof"
		proof[1].ID = "Different caller ID"
		return clock()
	}
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-snapshot-input", request)
	auth.now = clock
	if err != nil || !ack.OK || ack.Revision != original[0].Revision+1 {
		t.Fatal("caller mutation changed the reviewed path", ack, err)
	}
	replay, err := auth.backfillSyncCategory(t.Context(), token, "", "category-snapshot-input", syncCategoryBackfillRequest{Path: original})
	if err != nil || !reflect.DeepEqual(replay, ack) {
		t.Fatal("original path did not reconcile", replay, err)
	}
	if _, err = auth.backfillSyncCategory(t.Context(), token, "", "category-snapshot-input", request); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatal("changed proof matched the original fingerprint", err)
	}
}

func TestSyncCategoryBackfillSerializesCompetingProofs(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
	_, first := issueGrant(t, auth, token, "category-concurrent-first")
	_, second := issueGrant(t, auth, token, "category-concurrent-second")
	type result struct {
		ack ActionAck
		err error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, attempt := range []struct{ grant, key string }{{first, "category-concurrent-one"}, {second, "category-concurrent-two"}} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			ack, err := auth.backfillSyncCategory(t.Context(), token, attempt.grant, attempt.key, syncCategoryBackfillRequest{Path: proof})
			results <- result{ack, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	successes, conflicts := 0, 0
	for value := range results {
		switch {
		case value.err == nil && value.ack.OK && value.ack.Revision == proof[0].Revision+1:
			successes++
		case errors.Is(value.err, ErrRevisionConflict) && value.ack == (ActionAck{}):
			conflicts++
		default:
			t.Fatal("competing category proofs did not serialize", value)
		}
	}
	if successes != 1 || conflicts != 1 || scalar[int](t, s.db, "SELECT COUNT(*) FROM auth_reauth_grants WHERE consumed_at IS NOT NULL") != 1 {
		t.Fatal("competing proofs committed or consumed more than once")
	}
}

func TestSyncCategoryBackfillPreservesDeepExactPathIdentities(t *testing.T) {
	s, _, auth, token := taxonomyFixture(t)
	const count = 129
	proof := make([]ReviewCategoryProof, count)
	var parent any
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("legacy-category-%03d", index)
		if index == 0 {
			id = strings.Repeat("😀", 128)
		} else if index == 100 {
			id = "legacy/家\x00😀"
		}
		name := fmt.Sprintf("Exact category %03d", index)
		execSQL(t, s.db, "INSERT INTO categories(id,parent_id,name) VALUES(?,?,?)", id, parent, name)
		execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('category',?,1)", id)
		proof[count-1-index] = ReviewCategoryProof{ID: id, Name: name, Revision: 1}
		parent = id
	}
	_, grant := issueGrant(t, auth, token, "category-deep-grant")
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-deep-exact", syncCategoryBackfillRequest{Path: proof})
	if err != nil || !ack.OK || ack.Revision != 2 {
		t.Fatal("deep retained category path was not published", ack, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='category'") != count ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE entity_type='category' AND entity_revision=2") != count ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM projection_revisions WHERE entity_type='category' AND revision=2") != count {
		t.Fatal("deep path lost or duplicated a source, revision or frozen row")
	}
	for _, part := range []ReviewCategoryProof{proof[0], proof[28], proof[count-1]} {
		payload := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='category' AND entity_id=?", part.ID)
		var value CategoryData
		if err := json.Unmarshal([]byte(payload), &value); err != nil || value.ID != part.ID || value.Name != part.Name {
			t.Fatal("deep path changed retained exact identity", err)
		}
	}
}

func TestSyncCategoryBackfillHonorsRetentionAndDatasetScope(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
	floor := scalar[int64](t, s.db, "SELECT MIN(seq) FROM sync_changes")
	execSQL(t, s.db, "DELETE FROM sync_changes WHERE seq<=?", floor)
	execSQL(t, s.db, "UPDATE sync_state SET min_retained_seq=? WHERE singleton=1", floor)
	execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 SELECT 'category-foreign',server_instance_id,'different-epoch',1,0,'2026-12-08T00:00:00Z','2026-12-08T00:15:00Z','ready' FROM sync_state`)
	execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json) VALUES('category-foreign',0,'category',?,?,'{}')`, proof[0].ID, proof[0].Revision+100)
	_, grant := issueGrant(t, auth, token, "category-retention-grant")
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-retention-scope", syncCategoryBackfillRequest{Path: proof})
	if err != nil || !ack.OK || ack.Revision != proof[0].Revision+1 {
		t.Fatal("foreign-epoch history or truthful retention floor blocked valid source", ack, err)
	}
	if scalar[int64](t, s.db, "SELECT min_retained_seq FROM sync_state WHERE singleton=1") != floor ||
		scalar[int64](t, s.db, "SELECT entity_revision FROM sync_snapshot_rows WHERE snapshot_id='category-foreign'") != proof[0].Revision+100 {
		t.Fatal("category backfill changed the retained floor or foreign snapshot")
	}
}

func TestSyncCategoryBackfillRequiresSessionBoundGrantAndSupportsReplay(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	request := syncCategoryBackfillRequest{Path: proof}
	_, grant := issueGrant(t, auth, token, "category-grant-owner")
	_, other := login(t, auth)
	if ack, err := auth.backfillSyncCategory(t.Context(), other, grant, "category-wrong-session-again", request); !errors.Is(err, ErrReauthRequired) || ack != (ActionAck{}) {
		t.Fatal("another session consumed the grant", ack, err)
	}
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-grant-original", request)
	if err != nil || !ack.OK || ack.Revision != proof[0].Revision {
		t.Fatal("the original session could not consume the grant", ack, err)
	}
	if result, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-grant-reuse", request); !errors.Is(err, ErrReauthRequired) || result != (ActionAck{}) {
		t.Fatal("a consumed grant authorized another key", result, err)
	}
	if replay, err := auth.backfillSyncCategory(t.Context(), other, "", "category-grant-original", request); err != nil || replay != ack {
		t.Fatal("a fresh session could not reconcile the original key", replay, err)
	}
	_, expired := issueGrant(t, auth, token, "category-grant-expired")
	clock, base := auth.now, auth.now()
	auth.now = func() time.Time { return base.Add(reauthLifetime) }
	before := domainState(t, s)
	if result, err := auth.backfillSyncCategory(t.Context(), token, expired, "category-expired-grant", request); !errors.Is(err, ErrReauthRequired) || result != (ActionAck{}) {
		t.Fatal("expired grant authorized category backfill", result, err)
	}
	auth.now = clock
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(expired)) != 1 {
		t.Fatal("expired grant was consumed")
	}
	if result, err := auth.backfillSyncCategory(t.Context(), "bad-session", expired, "category-invalid-session", request); !errors.Is(err, ErrAuthentication) || result != (ActionAck{}) {
		t.Fatal("invalid session returned an acknowledgement", result, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	before = domainState(t, s)
	if result, err := auth.backfillSyncCategory(t.Context(), token, expired, "category-incomplete-session", request); !errors.Is(err, ErrPasswordChangeRequired) || result != (ActionAck{}) {
		t.Fatal("incomplete session authorized category backfill", result, err)
	}
	requireDomainState(t, s, before)
}

func TestSyncCategoryBackfillValidatesBoundariesAndSession(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	for _, invalid := range [][]ReviewCategoryProof{nil, {}, {proof[0], proof[0]}, {{ID: "", Name: "x", Revision: 1}}, {{ID: "x", Name: "", Revision: 1}}, {{ID: "x", Name: "x", Revision: 0}},
		{{ID: strings.Repeat("😀", 129), Name: "x", Revision: 1}}, {{ID: "x", Name: strings.Repeat("界", 201), Revision: 1}}, {{ID: "x", Name: string([]byte{0xff}), Revision: 1}},
		{{ID: "x", Name: "x", Revision: maxSafeInteger + 1}}, make([]ReviewCategoryProof, MaxReviewCategoryPath+1)} {
		if ack, err := auth.backfillSyncCategory(t.Context(), token, "", "category-invalid-input", syncCategoryBackfillRequest{Path: invalid}); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
			t.Fatal("invalid path accepted", ack, err)
		}
	}
	maximum := make([]ReviewCategoryProof, MaxReviewCategoryPath)
	for index := range maximum {
		maximum[index] = ReviewCategoryProof{ID: fmt.Sprintf("not-present-%04d", index), Name: "Valid name", Revision: 1}
	}
	if ack, err := auth.backfillSyncCategory(t.Context(), token, "", "category-max-path", syncCategoryBackfillRequest{Path: maximum}); !errors.Is(err, ErrNotFound) || ack != (ActionAck{}) {
		t.Fatal("maximum-length valid proof did not reach actual source lookup", ack, err)
	}
	request := syncCategoryBackfillRequest{Path: proof}
	if ack, err := auth.backfillSyncCategory(t.Context(), token, "", "short", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("invalid idempotency key returned a result", ack, err)
	}
	var absent *Auth
	if ack, err := absent.backfillSyncCategory(t.Context(), token, "", "category-nil-auth", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("nil auth returned a result", ack, err)
	}
	if ack, err := auth.backfillSyncCategory(nil, token, "", "category-nil-context", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("nil context returned a result", ack, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ack, err := auth.backfillSyncCategory(ctx, token, "", "category-canceled", request); !errors.Is(err, context.Canceled) || ack != (ActionAck{}) {
		t.Fatal("canceled category backfill returned a result", ack, err)
	}
	_, grant := issueGrant(t, auth, token, "category-session-grant")
	_, other := login(t, auth)
	if ack, err := auth.backfillSyncCategory(t.Context(), other, grant, "category-wrong-session", request); !errors.Is(err, ErrReauthRequired) || ack != (ActionAck{}) {
		t.Fatal("a different session consumed the grant", ack, err)
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("wrong-session attempt consumed the grant")
	}
}
