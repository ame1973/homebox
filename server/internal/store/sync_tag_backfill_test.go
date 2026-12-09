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
	"time"
)

func syncTagBackfillFixture(t *testing.T) (*Store, *Taxonomy, *Auth, string, ReviewTagProof, []Item) {
	t.Helper()
	s, catalog, auth, token := catalogFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Shared retained Tag")
	owners := make([]Item, 2)
	for i := range owners {
		owners[i] = createCatalogItem(t, catalog, token, ItemCreate{Name: fmt.Sprintf("Tag owner %d", i)})
		owners[i], err = catalog.ReplaceTags(t.Context(), token, fmt.Sprintf("tag-backfill-owner-%d", i), owners[i].ID, owners[i].Revision, []string{tag.ID})
		if err != nil {
			t.Fatal(err)
		}
	}
	return s, taxonomy, auth, token, reviewedTagProof(t, taxonomy, token, tag.ID), owners
}

func TestSyncTagBackfillPublishesOnlyReviewedTagAndReplays(t *testing.T) {
	s, taxonomy, auth, token, proof, owners := syncTagBackfillFixture(t)
	original := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	originalSeq := scalar[int64](t, s.db, "SELECT MAX(seq) FROM sync_changes WHERE entity_type='tag' AND entity_id=?", proof.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", owners[0].ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", projectionPair(owners[1].ID, proof.ID))
	_, grant := issueGrant(t, auth, token, "tag-backfill-grant")
	before := domainState(t, s)
	request := syncTagBackfillRequest{Tag: proof}
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-backfill-original", request)
	if err != nil || !ack.OK || ack.Revision != proof.Revision+1 {
		t.Fatal("missing Tag projection was not published", ack, err)
	}
	current := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	seq := scalar[int64](t, s.db, "SELECT MAX(seq) FROM sync_changes WHERE entity_type='tag' AND entity_id=?", proof.ID)
	if current != original || seq <= originalSeq || scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", seq) != current ||
		scalar[int64](t, s.db, "SELECT entity_revision FROM sync_changes WHERE seq=?", seq) != ack.Revision ||
		scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE seq=?", originalSeq) != original {
		t.Fatal("Tag backfill changed source or retained bytes")
	}
	after := domainState(t, s)
	for _, table := range []string{"tags", "items", "item_tags", "item_units", "stock_balances", "inventory_events", "search_documents", "unit_search_documents"} {
		if before[table] != after[table] {
			t.Fatal("Tag backfill changed unrelated source", table)
		}
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='item' AND entity_id=?", owners[0].ID) != 0 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", projectionPair(owners[1].ID, proof.ID)) != 0 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_changes WHERE seq>?", originalSeq) != 1 {
		t.Fatal("Tag backfill repaired an unrelated projection or published another change")
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("backfill did not consume its grant")
	}
	for _, value := range after {
		if strings.Contains(value, grant) {
			t.Fatal("raw grant was persisted")
		}
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM security_audit WHERE instr(details_json,?)>0", grant) != 0 {
		t.Fatal("raw grant appeared in security audit")
	}
	changed := request
	changed.Tag.Name += " changed"
	if result, err := auth.backfillSyncTag(t.Context(), token, "", "tag-backfill-original", changed); !errors.Is(err, ErrIdempotencyConflict) || result != (ActionAck{}) {
		t.Fatal("changed proof reused the original key", result, err)
	}
	if _, err = taxonomy.DeleteTag(t.Context(), token, "tag-backfill-remove", proof.ID, ack.Revision); err != nil {
		t.Fatal(err)
	}
	_, freshToken := login(t, auth)
	if replay, err := auth.backfillSyncTag(t.Context(), freshToken, "", "tag-backfill-original", request); err != nil || !reflect.DeepEqual(replay, ack) {
		t.Fatal("fresh-session replay required the removed source or another grant", replay, err)
	}
	if status, err := auth.ReadSyncStatus(t.Context(), freshToken); err != nil || status.BootstrapReady || status.RetentionEnabled {
		t.Fatal("one Tag backfill enabled synchronization", err)
	}
}

func TestSyncTagBackfillUnblocksExplicitReviewTarget(t *testing.T) {
	s, catalog, reviews, auth, _, token := reviewFixture(t)
	taxonomy, err := NewTaxonomy(auth)
	if err != nil {
		t.Fatal(err)
	}
	tag := createTag(t, taxonomy, token, "Reviewed shared tag")
	other := createCatalogItem(t, catalog, token, ItemCreate{Name: "Existing shared owner"})
	if _, err = catalog.ReplaceTags(t.Context(), token, "backfill-review-other", other.ID, other.Revision, []string{tag.ID}); err != nil {
		t.Fatal(err)
	}
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Review target owner"})
	proof := reviewedTagProof(t, taxonomy, token, tag.ID)
	seedSyncReviewSource(t, s, item.ID, "tag-backfill-review", "tag", "needs_review", "unreviewed candidate", nil, nil, nil, nil)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", tag.ID)
	decision := ReviewDecision{Action: "accept", ItemRevision: item.Revision, TagTarget: &proof}
	if result, err := reviews.Decide(t.Context(), token, "tag-backfill-review-decision", "tag-backfill-review", 1, decision); !errors.Is(err, errSyncTaxonomyUncovered) || result != (Review{}) {
		t.Fatal("review accepted a missing Tag current", result, err)
	}
	_, grant := issueGrant(t, auth, token, "tag-review-backfill-grant")
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-review-backfill", syncTagBackfillRequest{Tag: proof})
	if err != nil || !ack.OK || ack.Revision != proof.Revision+1 {
		t.Fatal("Tag backfill did not publish the reviewed target", ack, err)
	}
	proof.Revision = ack.Revision
	if result, err := reviews.Decide(t.Context(), token, "tag-backfill-review-decision", "tag-backfill-review", 1, decision); err != nil || result.State != "accepted" ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE tag_id=? AND item_id IN (?,?)", tag.ID, item.ID, other.ID) != 2 {
		t.Fatal("fresh proof did not unblock the explicit review without removing its shared owner", result, err)
	}
}

func TestSyncTagBackfillPreservesValidCurrentBytesOnNoOp(t *testing.T) {
	s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
	payload := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, []byte(payload), "", "  "); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=? WHERE entity_type='tag' AND entity_id=?", formatted.String(), proof.ID)
	_, grant := issueGrant(t, auth, token, "tag-noop-grant")
	before := domainState(t, s)
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-backfill-noop", syncTagBackfillRequest{Tag: proof})
	if err != nil || !ack.OK || ack.Revision != proof.Revision {
		t.Fatal("valid Tag current did not remain a no-op", ack, err)
	}
	after := domainState(t, s)
	for _, table := range []string{"tags", "items", "item_tags", "projection_revisions", "current_projections", "sync_changes", "data_revision"} {
		if before[table] != after[table] {
			t.Fatal("no-op republished or reformatted a projection", table)
		}
	}
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("explicit no-op did not consume its grant")
	}
}

func TestSyncTagBackfillRejectsInvalidSourceAndHistory(t *testing.T) {
	for _, damage := range []string{"missing grant", "stale name", "stale revision", "missing tag", "invalid tag source", "invalid tag current", "missing tag counter", "invalid item source", "invalid item current", "missing item counter", "invalid membership current", "missing membership counter", "empty owner identity", "tag change", "tag snapshot", "item change", "item snapshot", "membership change", "membership snapshot", "tag overflow", "catalog missing", "catalog negative", "catalog overflow", "watermark overflow"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof, owners := syncTagBackfillFixture(t)
			_, grant := issueGrant(t, auth, token, "tag-invalid-grant")
			request := syncTagBackfillRequest{Tag: proof}
			identity := projectionPair(owners[0].ID, proof.ID)
			want := error(ErrDomainState)
			switch damage {
			case "missing grant":
				grant, want = "", ErrReauthRequired
			case "stale name":
				request.Tag.Name += " changed"
				want = ErrRevisionConflict
			case "stale revision":
				request.Tag.Revision++
				want = ErrRevisionConflict
			case "missing tag":
				execSQL(t, s.db, "DELETE FROM tags WHERE id=?", proof.ID)
				want = ErrNotFound
			case "invalid tag source":
				execSQL(t, s.db, "UPDATE tags SET name=CAST(X'FF' AS TEXT) WHERE id=?", proof.ID)
			case "invalid tag current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='tag' AND entity_id=?", proof.ID)
			case "missing tag counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='tag' AND entity_id=?", proof.ID)
			case "invalid item source":
				execSQL(t, s.db, "UPDATE items SET name=CAST(X'FF' AS TEXT) WHERE id=?", owners[0].ID)
			case "invalid item current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='item' AND entity_id=?", owners[0].ID)
			case "missing item counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", owners[0].ID)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item' AND entity_id=?", owners[0].ID)
			case "invalid membership current":
				execSQL(t, s.db, "UPDATE current_projections SET payload_json='{}' WHERE entity_type='item_tag' AND entity_id=?", identity)
			case "missing membership counter":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity)
				execSQL(t, s.db, "DELETE FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity)
			case "empty owner identity":
				execSQL(t, s.db, "INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES('','Empty owner','individual','2026','2026')")
				execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES('',?)", proof.ID)
			case "tag change", "item change", "membership change", "tag snapshot", "item snapshot", "membership snapshot":
				kind, selected := "tag", proof.ID
				if strings.HasPrefix(damage, "item ") {
					kind, selected = "item", owners[0].ID
				} else if strings.HasPrefix(damage, "membership ") {
					kind, selected = "item_tag", identity
				}
				if strings.HasSuffix(damage, "change") {
					execSQL(t, s.db, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) VALUES(?,?,'delete',100,NULL,'2026-12-08T00:00:00Z')`, kind, selected)
				} else {
					execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status) SELECT 'tag-newer',server_instance_id,dataset_epoch,1,0,'2026','2026','ready' FROM sync_state`)
					execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json) VALUES('tag-newer',0,?,?,100,'{}')`, kind, selected)
				}
			case "tag overflow":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
				execSQL(t, s.db, "UPDATE projection_revisions SET revision=? WHERE entity_type='tag' AND entity_id=?", maxSafeInteger, proof.ID)
				request.Tag.Revision, want = maxSafeInteger, ErrRevisionOverflow
			case "catalog missing":
				execSQL(t, s.db, "DELETE FROM data_revision WHERE scope='catalog'")
			case "catalog negative":
				execSQL(t, s.db, "UPDATE data_revision SET revision=-1 WHERE scope='catalog'")
			case "catalog overflow":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
				execSQL(t, s.db, "UPDATE data_revision SET revision=? WHERE scope='catalog'", maxSafeInteger)
				want = ErrRevisionOverflow
			case "watermark overflow":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
				execSQL(t, s.db, "UPDATE sqlite_sequence SET seq=? WHERE name='sync_changes'", maxSafeInteger)
				want = ErrRevisionOverflow
			}
			before := domainState(t, s)
			ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-invalid-source", request)
			if !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("invalid Tag authority was accepted", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if grant != "" && scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed backfill consumed its grant")
			}
		})
	}
}

func TestSyncTagBackfillRollsBackLateWrites(t *testing.T) {
	for _, damage := range []string{"tag source", "tag current", "equivalent tag current", "missing tag current", "tag counter", "owner source", "owner current", "equivalent owner current", "owner current added", "owner counter", "membership removed", "membership added", "membership current", "equivalent membership current", "membership current added", "membership counter", "frozen", "frozen timestamp", "frozen tombstone", "missing frozen", "duplicate frozen", "extra change", "catalog revision", "dataset instance", "retention floor", "grant", "session", "receipt signer", "search signer", "snapshot signer", "ignored current", "ignored frozen", "deferred commit"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof, owners := syncTagBackfillFixture(t)
			execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
			if damage == "membership added" {
				execSQL(t, s.db, "INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES('extra','Extra owner','individual','2026','2026')")
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item','extra',1)")
				execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair("extra", proof.ID))
			}
			_, grant := issueGrant(t, auth, token, "tag-late-grant")
			statement, timing, want := "", "AFTER UPDATE OF last_seen_at ON sessions", error(ErrDomainState)
			switch damage {
			case "tag source":
				statement = "UPDATE tags SET name='Changed tag' WHERE id='" + proof.ID + "'"
			case "tag current":
				statement = "UPDATE current_projections SET payload_json=json_set(payload_json,'$.name','Changed') WHERE entity_type='tag' AND entity_id='" + proof.ID + "'"
			case "equivalent tag current":
				statement = "UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='tag' AND entity_id='" + proof.ID + "'"
			case "missing tag current":
				statement = "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id='" + proof.ID + "'"
			case "tag counter":
				statement = "UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='tag' AND entity_id='" + proof.ID + "'"
			case "owner source":
				statement = "UPDATE items SET name='Changed owner' WHERE id='" + owners[0].ID + "'"
			case "owner current":
				statement = "DELETE FROM current_projections WHERE entity_type='item' AND entity_id='" + owners[0].ID + "'"
			case "equivalent owner current":
				statement = "UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='item' AND entity_id='" + owners[0].ID + "'"
			case "owner current added":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item' AND entity_id=?", owners[0].ID)
				statement = fmt.Sprintf(`INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) SELECT entity_type,entity_id,entity_revision,projection_json,created_at FROM sync_changes WHERE entity_type='item' AND entity_id='%s' ORDER BY seq DESC LIMIT 1`, owners[0].ID)
			case "owner counter":
				statement = "UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='item' AND entity_id='" + owners[0].ID + "'"
			case "membership removed":
				statement = fmt.Sprintf("DELETE FROM item_tags WHERE item_id='%s' AND tag_id='%s'", owners[0].ID, proof.ID)
			case "membership added":
				statement = fmt.Sprintf("INSERT INTO item_tags(item_id,tag_id) VALUES('extra','%s')", proof.ID)
			case "membership current":
				statement = fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", owners[0].ID, proof.ID)
			case "equivalent membership current":
				statement = fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", owners[0].ID, proof.ID)
			case "membership current added":
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", projectionPair(owners[0].ID, proof.ID))
				statement = fmt.Sprintf(`INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) SELECT entity_type,entity_id,entity_revision,projection_json,created_at FROM sync_changes WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s') ORDER BY seq DESC LIMIT 1`, owners[0].ID, proof.ID)
			case "membership counter":
				statement = fmt.Sprintf("UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='item_tag' AND entity_id=json_array('%s','%s')", owners[0].ID, proof.ID)
			case "frozen", "frozen timestamp", "frozen tombstone":
				execSQL(t, s.db, "DROP TRIGGER sync_changes_no_update")
				update := "projection_json=json_set(projection_json,'$.name','Changed')"
				if damage == "frozen timestamp" {
					update = "created_at='2000-01-01T00:00:00Z'"
				} else if damage == "frozen tombstone" {
					update = "operation='delete',projection_json=NULL"
				}
				statement = fmt.Sprintf("UPDATE sync_changes SET %s WHERE entity_type='tag' AND entity_id='%s' AND entity_revision=%d", update, proof.ID, proof.Revision+1)
			case "missing frozen":
				statement = fmt.Sprintf("DELETE FROM sync_changes WHERE entity_type='tag' AND entity_id='%s' AND entity_revision=%d", proof.ID, proof.Revision+1)
			case "duplicate frozen":
				statement = fmt.Sprintf("INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) SELECT entity_type,entity_id,operation,entity_revision,projection_json,created_at FROM sync_changes WHERE entity_type='tag' AND entity_id='%s' AND entity_revision=%d", proof.ID, proof.Revision+1)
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
				execSQL(t, s.db, "DROP TRIGGER sync_search_signer_no_update")
				statement, want = "UPDATE sync_search_signer SET key_proof=zeroblob(32)", ErrAuthState
			case "snapshot signer":
				statement, want = "INSERT INTO sync_snapshot_signer VALUES(1,X'"+hex.EncodeToString(syncSnapshotSignerProof(auth.serverSecret))+"')", ErrAuthState
			case "ignored current":
				timing, statement = "BEFORE INSERT ON current_projections WHEN NEW.entity_type='tag'", "SELECT RAISE(IGNORE)"
			case "ignored frozen":
				timing, statement = "BEFORE INSERT ON sync_changes WHEN NEW.entity_type='tag'", "SELECT RAISE(IGNORE)"
			case "deferred commit":
				execSQL(t, s.db, `CREATE TABLE tag_backfill_guard(id TEXT REFERENCES admin_accounts(id) DEFERRABLE INITIALLY DEFERRED) STRICT`)
				timing, statement, want = "AFTER INSERT ON mutation_events WHEN NEW.operation='internal_sync_tag_backfill'", "INSERT INTO tag_backfill_guard VALUES('missing')", nil
			}
			execSQL(t, s.db, "CREATE TRIGGER tag_backfill_failure "+timing+" BEGIN "+statement+"; END")
			before := domainState(t, s)
			ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-late-backfill", syncTagBackfillRequest{Tag: proof})
			if err == nil || want != nil && !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("late damage returned an acknowledgement", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed backfill consumed its grant")
			}
			if damage == "deferred commit" && scalar[int](t, s.db, "SELECT COUNT(*) FROM tag_backfill_guard") != 0 {
				t.Fatal("failed commit retained its deferred row")
			}
		})
	}
}

func TestSyncTagBackfillRollsBackNoOpAndGrantTriggeredDamage(t *testing.T) {
	for _, damage := range []string{"noop tag", "noop owner", "noop member", "noop catalog", "noop extra change", "noop grant", "grant owner", "grant member", "grant owner published", "grant member published"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof, owners := syncTagBackfillFixture(t)
			if strings.HasSuffix(damage, " published") {
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
			}
			_, grant := issueGrant(t, auth, token, "tag-noop-late-grant")
			timing, statement, want := "AFTER UPDATE OF last_seen_at ON sessions", "", error(ErrDomainState)
			switch damage {
			case "noop tag":
				statement = "UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='tag' AND entity_id='" + proof.ID + "'"
			case "noop owner", "grant owner", "grant owner published":
				statement = "UPDATE items SET name='Changed owner' WHERE id='" + owners[0].ID + "'"
			case "noop member", "grant member", "grant member published":
				statement = fmt.Sprintf("DELETE FROM item_tags WHERE item_id='%s' AND tag_id='%s'", owners[0].ID, proof.ID)
			case "noop catalog":
				statement = "UPDATE data_revision SET revision=revision+1 WHERE scope='catalog'"
			case "noop extra change":
				statement = `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at) VALUES('tag','unexpected','delete',1,NULL,'2026-12-08T00:00:00Z')`
			case "noop grant":
				statement, want = "UPDATE auth_reauth_grants SET consumed_at=NULL WHERE token_hash='"+authDigest(grant)+"'", ErrAuthState
			}
			if strings.HasPrefix(damage, "grant ") {
				timing = "AFTER UPDATE OF consumed_at ON auth_reauth_grants"
			}
			execSQL(t, s.db, "CREATE TRIGGER tag_noop_failure "+timing+" BEGIN "+statement+"; END")
			before := domainState(t, s)
			ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-noop-late", syncTagBackfillRequest{Tag: proof})
			if !errors.Is(err, want) || ack != (ActionAck{}) {
				t.Fatal("changed authority returned an acknowledgement", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed no-op consumed its grant")
			}
		})
	}
}

func TestSyncTagBackfillPreservesLargeExactOwnerSet(t *testing.T) {
	s, taxonomy, auth, token := taxonomyFixture(t)
	tag := createTag(t, taxonomy, token, "Many owners")
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const count = 209
	for i := range count {
		id := fmt.Sprintf("owner-%03d", i)
		if i == 0 {
			id = strings.Repeat("😀", 128)
		} else if i == 100 {
			id = "owner/家\x00😀"
		}
		execSyncCoverageSQL(t, tx, "INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES(?,'Owner','individual','2026','2026')", id)
		execSyncCoverageSQL(t, tx, "INSERT INTO projection_revisions VALUES('item',?,1)", id)
		execSyncCoverageSQL(t, tx, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", id, tag.ID)
		execSyncCoverageSQL(t, tx, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", projectionPair(id, tag.ID))
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", tag.ID)
	_, grant := issueGrant(t, auth, token, "tag-many-grant")
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-many-owners", syncTagBackfillRequest{Tag: ReviewTagProof{ID: tag.ID, Name: tag.Name, Revision: tag.Revision}})
	if err != nil || !ack.OK || ack.Revision != tag.Revision+1 {
		t.Fatal("large retained owner set was not preserved", ack, err)
	}
	if scalar[int](t, s.db, "SELECT COUNT(*) FROM item_tags WHERE tag_id=?", tag.ID) != count ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM current_projections WHERE entity_type IN ('item','item_tag')") != 0 {
		t.Fatal("backfill changed an owner or repaired an unrelated current")
	}
	execSQL(t, s.db, "UPDATE items SET name=CAST(X'FF' AS TEXT) WHERE id='owner-208'")
	_, nextGrant := issueGrant(t, auth, token, "tag-many-invalid-grant")
	before := domainState(t, s)
	request := syncTagBackfillRequest{Tag: ReviewTagProof{ID: tag.ID, Name: tag.Name, Revision: ack.Revision}}
	if result, err := auth.backfillSyncTag(t.Context(), token, nextGrant, "tag-many-late-damage", request); !errors.Is(err, ErrDomainState) || result != (ActionAck{}) {
		t.Fatal("a damaged owner beyond the first 200 was skipped", result, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(nextGrant)) != 1 {
		t.Fatal("damaged late owner consumed the grant")
	}
}

func TestSyncTagBackfillDoesNotCertifyOrphanMemberships(t *testing.T) {
	s, _, auth, token := taxonomyFixture(t)
	proof := ReviewTagProof{ID: "\x00/家" + strings.Repeat("😀", 125), Name: "Exact\x00家 &", Revision: 1}
	execSQL(t, s.db, "INSERT INTO tags(id,name) VALUES(?,?)", proof.ID, proof.Name)
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('tag',?,1)", proof.ID)
	execSQL(t, s.db, "INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES('orphan','Orphan owner','individual','2026','2026')")
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item','orphan',1)")
	identity := projectionPair("orphan", proof.ID)
	execSQL(t, s.db, "INSERT INTO projection_revisions VALUES('item_tag',?,1)", identity)
	payload, err := json.Marshal(struct {
		ItemID string `json:"item_id"`
		TagID  string `json:"tag_id"`
	}{"orphan", proof.ID})
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s.db, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) VALUES('item_tag',?,1,?,'2026')`, identity, string(payload))
	_, grant := issueGrant(t, auth, token, "tag-orphan-grant")
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-exact-with-orphan", syncTagBackfillRequest{Tag: proof})
	if err != nil || !ack.OK || ack.Revision != 2 {
		t.Fatal("exact Tag without actual owners was not published", ack, err)
	}
	published := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	var value TagData
	if err = json.Unmarshal([]byte(published), &value); err != nil || value.ID != proof.ID || value.Name != proof.Name ||
		scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='item_tag' AND entity_id=?", identity) != string(payload) {
		t.Fatal("exact source or unrelated orphan current changed", err)
	}
	withQueryOnlySearchTx(t, s, func(tx *sql.Tx) {
		if count, err := verifySyncItemTagCoverage(t.Context(), tx); !errors.Is(err, ErrDomainState) || count != 0 {
			t.Fatal("single-Tag backfill incorrectly certified orphan coverage", count, err)
		}
	})
}

func TestSyncTagBackfillHonorsRetentionAndDatasetScope(t *testing.T) {
	s, _, auth, token, proof, owners := syncTagBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	floor := scalar[int64](t, s.db, "SELECT MIN(seq) FROM sync_changes")
	execSQL(t, s.db, "DELETE FROM sync_changes WHERE seq<=?", floor)
	execSQL(t, s.db, "UPDATE sync_state SET min_retained_seq=? WHERE singleton=1", floor)
	execSQL(t, s.db, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status) SELECT 'tag-foreign',server_instance_id,'different-epoch',1,0,'2026','2026','ready' FROM sync_state`)
	for ordinal, entry := range []struct{ kind, id string }{{"tag", proof.ID}, {"item", owners[0].ID}, {"item_tag", projectionPair(owners[0].ID, proof.ID)}} {
		execSQL(t, s.db, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json) VALUES('tag-foreign',?,?,?,100,'{}')`, ordinal, entry.kind, entry.id)
	}
	_, grant := issueGrant(t, auth, token, "tag-retention-grant")
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-retention-scope", syncTagBackfillRequest{Tag: proof})
	if err != nil || !ack.OK || ack.Revision != proof.Revision+1 || scalar[int64](t, s.db, "SELECT min_retained_seq FROM sync_state WHERE singleton=1") != floor ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_snapshot_rows WHERE snapshot_id='tag-foreign' AND entity_revision=100") != 3 {
		t.Fatal("foreign-epoch snapshots or truthful retention floor blocked valid source", ack, err)
	}
}

func TestSyncTagBackfillRequiresSessionBoundGrantAndSerializesProofs(t *testing.T) {
	s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
	request := syncTagBackfillRequest{Tag: proof}
	_, first := issueGrant(t, auth, token, "tag-grant-first")
	_, otherToken := login(t, auth)
	if ack, err := auth.backfillSyncTag(t.Context(), otherToken, first, "tag-wrong-session", request); !errors.Is(err, ErrReauthRequired) || ack != (ActionAck{}) {
		t.Fatal("another session consumed the grant", ack, err)
	}
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	_, second := issueGrant(t, auth, token, "tag-grant-second")
	type result struct {
		ack ActionAck
		err error
	}
	results, start := make(chan result, 2), make(chan struct{})
	var workers sync.WaitGroup
	for _, attempt := range []struct{ grant, key string }{{first, "tag-concurrent-one"}, {second, "tag-concurrent-two"}} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			ack, err := auth.backfillSyncTag(t.Context(), token, attempt.grant, attempt.key, request)
			results <- result{ack, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	successes, conflicts := 0, 0
	for value := range results {
		switch {
		case value.err == nil && value.ack.OK && value.ack.Revision == proof.Revision+1:
			successes++
		case errors.Is(value.err, ErrRevisionConflict) && value.ack == (ActionAck{}):
			conflicts++
		default:
			t.Fatal("competing Tag proofs did not serialize", value)
		}
	}
	if successes != 1 || conflicts != 1 || scalar[int](t, s.db, "SELECT COUNT(*) FROM auth_reauth_grants WHERE consumed_at IS NOT NULL") != 1 {
		t.Fatal("competing Tag proofs committed or consumed more than once")
	}
	latest := proof
	latest.Revision++
	consumed := first
	if scalar[int](t, s.db, "SELECT consumed_at IS NOT NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(consumed)) == 0 {
		consumed = second
	}
	if ack, err := auth.backfillSyncTag(t.Context(), token, consumed, "tag-consumed-grant", syncTagBackfillRequest{Tag: latest}); !errors.Is(err, ErrReauthRequired) || ack != (ActionAck{}) {
		t.Fatal("a consumed grant authorized another key", ack, err)
	}
	_, expired := issueGrant(t, auth, token, "tag-expired-grant")
	clock, base := auth.now, auth.now()
	auth.now = func() time.Time { return base.Add(reauthLifetime) }
	before := domainState(t, s)
	if ack, err := auth.backfillSyncTag(t.Context(), token, expired, "tag-expired-key", syncTagBackfillRequest{Tag: latest}); !errors.Is(err, ErrReauthRequired) || ack != (ActionAck{}) {
		t.Fatal("expired grant authorized backfill", ack, err)
	}
	auth.now = clock
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(expired)) != 1 {
		t.Fatal("expired grant was consumed")
	}
	if ack, err := auth.backfillSyncTag(t.Context(), "bad-session", expired, "tag-invalid-session", syncTagBackfillRequest{Tag: latest}); !errors.Is(err, ErrAuthentication) || ack != (ActionAck{}) {
		t.Fatal("invalid session returned an acknowledgement", ack, err)
	}
	execSQL(t, s.db, "UPDATE admin_accounts SET must_change_password=1")
	if ack, err := auth.backfillSyncTag(t.Context(), token, expired, "tag-incomplete-session", syncTagBackfillRequest{Tag: latest}); !errors.Is(err, ErrPasswordChangeRequired) || ack != (ActionAck{}) {
		t.Fatal("incomplete session authorized backfill", ack, err)
	}
}

func TestSyncTagBackfillRejectsInvalidInput(t *testing.T) {
	s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
	before := domainState(t, s)
	for _, invalid := range []ReviewTagProof{{}, {ID: proof.ID, Name: "", Revision: proof.Revision}, {ID: proof.ID, Name: proof.Name, Revision: 0}, {ID: proof.ID, Name: proof.Name, Revision: maxSafeInteger + 1}, {ID: strings.Repeat("x", 129), Name: proof.Name, Revision: proof.Revision}} {
		if ack, err := auth.backfillSyncTag(t.Context(), token, "", "tag-invalid-input", syncTagBackfillRequest{Tag: invalid}); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
			t.Fatal("invalid Tag proof was accepted", ack, err)
		}
	}
	request := syncTagBackfillRequest{Tag: proof}
	var absent *Auth
	if ack, err := absent.backfillSyncTag(t.Context(), token, "", "tag-nil-auth", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("nil auth returned an acknowledgement", ack, err)
	}
	if ack, err := auth.backfillSyncTag(nil, token, "", "tag-nil-context", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("nil context returned an acknowledgement", ack, err)
	}
	if ack, err := auth.backfillSyncTag(t.Context(), token, "", "short", request); !errors.Is(err, ErrDomainInput) || ack != (ActionAck{}) {
		t.Fatal("invalid idempotency key returned an acknowledgement", ack, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ack, err := auth.backfillSyncTag(ctx, token, "", "tag-canceled", request); !errors.Is(err, context.Canceled) || ack != (ActionAck{}) {
		t.Fatal("canceled backfill returned an acknowledgement", ack, err)
	}
	requireDomainState(t, s, before)
}
