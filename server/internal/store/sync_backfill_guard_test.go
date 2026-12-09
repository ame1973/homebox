package store

import (
	"errors"
	"fmt"
	"testing"
)

func TestSyncBackfillsRejectUnexpectedCurrentBeforePublication(t *testing.T) {
	for _, kind := range []string{"item", "search_doc", "category"} {
		for _, timing := range []string{"grant", "revision", "before insert"} {
			t.Run(kind+"/"+timing, func(t *testing.T) {
				var s *Store
				var auth *Auth
				var token, id string
				var run func(string) (ActionAck, error)
				switch kind {
				case "item", "search_doc":
					var catalog *Catalog
					s, catalog, auth, token = catalogFixture(t)
					item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Backfill guard owner"})
					id = item.ID
					if kind == "item" {
						request := syncItemBackfillRequest{ItemID: item.ID, ItemRevision: item.Revision}
						run = func(grant string) (ActionAck, error) {
							return auth.backfillSyncItem(t.Context(), token, grant, "guarded-item-key", request)
						}
					} else {
						id = projectionPair("item", item.ID)
						request := syncSearchBackfillRequest{EntityType: "item", EntityID: item.ID, ItemID: item.ID, ItemRevision: item.Revision}
						run = func(grant string) (ActionAck, error) {
							return auth.backfillSyncSearch(t.Context(), token, grant, "guarded-search-key", request)
						}
					}
				case "category":
					var proof []ReviewCategoryProof
					s, _, auth, token, proof = syncCategoryBackfillFixture(t)
					id = proof[0].ID
					request := syncCategoryBackfillRequest{Path: proof}
					run = func(grant string) (ActionAck, error) {
						return auth.backfillSyncCategory(t.Context(), token, grant, "guarded-category-key", request)
					}
				}
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type=? AND entity_id=?", kind, id)
				_, grant := issueGrant(t, auth, token, "backfill-current-guard-grant")
				quoted := scalar[string](t, s.db, "SELECT quote(?)", id)
				switch timing {
				case "grant":
					execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER inject_guarded_current AFTER UPDATE OF consumed_at ON auth_reauth_grants BEGIN
 INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 SELECT entity_type,entity_id,entity_revision,projection_json,created_at FROM sync_changes
 WHERE entity_type='%s' AND entity_id=%s ORDER BY seq DESC LIMIT 1; END`, kind, quoted))
				case "revision":
					execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER inject_guarded_current AFTER UPDATE OF revision ON projection_revisions
 WHEN NEW.entity_type='%s' AND NEW.entity_id=%s BEGIN
 INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 SELECT NEW.entity_type,NEW.entity_id,NEW.revision,projection_json,created_at FROM sync_changes
 WHERE entity_type=NEW.entity_type AND entity_id=NEW.entity_id ORDER BY seq DESC LIMIT 1; END`, kind, quoted))
				case "before insert":
					execSQL(t, s.db, "CREATE TABLE guard_current_once(id INTEGER PRIMARY KEY) STRICT")
					execSQL(t, s.db, "INSERT INTO guard_current_once VALUES(1)")
					execSQL(t, s.db, fmt.Sprintf(`CREATE TRIGGER inject_guarded_current BEFORE INSERT ON current_projections
 WHEN NEW.entity_type='%s' AND NEW.entity_id=%s AND EXISTS(SELECT 1 FROM guard_current_once) BEGIN
 DELETE FROM guard_current_once;
 INSERT INTO current_projections(entity_type,entity_id,entity_revision,projection_version,payload_json,updated_at)
 VALUES(NEW.entity_type,NEW.entity_id,NEW.entity_revision,NEW.projection_version,NEW.payload_json,NEW.updated_at); END`, kind, quoted))
				}
				before := domainState(t, s)
				proofCount := scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs")
				ack, err := run(grant)
				if err == nil || ack != (ActionAck{}) {
					t.Errorf("unexpected current projection was overwritten: %v %v", ack, err)
					return
				}
				requireDomainState(t, s, before)
				if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 ||
					scalar[int](t, s.db, "SELECT COUNT(*) FROM sync_search_proofs") != proofCount {
					t.Fatal("rejected publication consumed the grant or changed search proofs")
				}
				if timing == "before insert" && scalar[int](t, s.db, "SELECT COUNT(*) FROM guard_current_once") != 1 {
					t.Fatal("failed insert did not roll back its trigger")
				}
			})
		}
	}
}

func TestSyncCategoryBackfillRejectsChangedExistingCurrentBeforePublication(t *testing.T) {
	for _, damage := range []string{"changed", "removed"} {
		for _, timing := range []string{"grant", "revision"} {
			t.Run(damage+"/"+timing, func(t *testing.T) {
				s, _, auth, token, proof := syncCategoryBackfillFixture(t)
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
				_, grant := issueGrant(t, auth, token, "category-existing-current-grant")
				quoted := scalar[string](t, s.db, "SELECT quote(?)", proof[1].ID)
				statement := fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='category' AND entity_id=%s", quoted)
				if damage == "removed" {
					statement = fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='category' AND entity_id=%s", quoted)
				}
				trigger := "AFTER UPDATE OF consumed_at ON auth_reauth_grants"
				if timing == "revision" {
					trigger = fmt.Sprintf("AFTER UPDATE OF revision ON projection_revisions WHEN NEW.entity_type='category' AND NEW.entity_id=%s", quoted)
				}
				execSQL(t, s.db, "CREATE TRIGGER alter_existing_category "+trigger+" BEGIN "+statement+"; END")
				before := domainState(t, s)
				ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-existing-current-key", syncCategoryBackfillRequest{Path: proof})
				if err == nil || ack != (ActionAck{}) {
					t.Errorf("changed existing Category projection was overwritten: %v %v", ack, err)
					return
				}
				requireDomainState(t, s, before)
				if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
					t.Fatal("failed Category backfill consumed its grant")
				}
			})
		}
	}
}

func TestSyncCategoryBackfillWithholdsIgnoredConditionalUpdate(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
	_, grant := issueGrant(t, auth, token, "category-ignore-update-grant")
	quoted := scalar[string](t, s.db, "SELECT quote(?)", proof[1].ID)
	execSQL(t, s.db, "CREATE TRIGGER ignore_category_update BEFORE UPDATE ON current_projections WHEN OLD.entity_type='category' AND OLD.entity_id="+quoted+" BEGIN SELECT RAISE(IGNORE); END")
	before := domainState(t, s)
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-ignore-update-key", syncCategoryBackfillRequest{Path: proof})
	if !errors.Is(err, ErrDomainState) || ack != (ActionAck{}) {
		t.Fatal("ignored conditional current update returned success", ack, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("ignored current update consumed its grant")
	}
}

func TestSyncCategoryBackfillMatchesExactRetainedCurrentBytes(t *testing.T) {
	s, _, auth, token, proof := syncCategoryBackfillFixture(t)
	payload := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[1].ID)
	retainedPayload, retainedInstant := " \n"+payload+"\n ", "retained\x00instant"
	execSQL(t, s.db, "UPDATE current_projections SET payload_json=?,updated_at=? WHERE entity_type='category' AND entity_id=?", retainedPayload, retainedInstant, proof[1].ID)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[0].ID)
	_, grant := issueGrant(t, auth, token, "category-exact-prior-grant")
	ack, err := auth.backfillSyncCategory(t.Context(), token, grant, "category-exact-prior-key", syncCategoryBackfillRequest{Path: proof})
	if err != nil || !ack.OK || ack.Revision != proof[0].Revision+1 {
		t.Fatal("exact retained current bytes could not be conditionally republished", ack, err)
	}
	current := scalar[string](t, s.db, "SELECT payload_json FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[1].ID)
	revision := scalar[int64](t, s.db, "SELECT entity_revision FROM current_projections WHERE entity_type='category' AND entity_id=?", proof[1].ID)
	if current != payload || revision != proof[1].Revision+1 ||
		scalar[string](t, s.db, "SELECT projection_json FROM sync_changes WHERE entity_type='category' AND entity_id=? AND entity_revision=?", proof[1].ID, revision) != current {
		t.Fatal("conditional publication lost actual source, revision or frozen payload")
	}
}

func TestSyncBackfillGuardRejectsDuplicateStaging(t *testing.T) {
	s, catalog, _, token := catalogFixture(t)
	item := createCatalogItem(t, catalog, token, ItemCreate{Name: "Guard staging"})
	before := domainState(t, s)
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	current, present, err := readSyncBackfillCurrent(t.Context(), tx, "item", item.ID)
	if err != nil || !present {
		t.Fatal("fixture did not contain an actual current Item projection", err)
	}
	mutation := &mutationTx{ctx: t.Context(), tx: tx, pending: make(map[projectionKey]pendingProjection)}
	if revision, err := mutation.touchBackfill("unknown", item.ID, current, true); !errors.Is(err, ErrDomainInput) || revision != 0 {
		t.Fatal("an invalid projection kind was staged", revision, err)
	}
	if revision, err := mutation.touchBackfill("item", item.ID, current, true); err != nil || revision != item.Revision+1 {
		t.Fatal("the initial reviewed current was not staged", revision, err)
	}
	if revision, err := mutation.touchBackfill("item", item.ID, syncBackfillCurrent{}, false); !errors.Is(err, ErrDomainState) || revision != 0 {
		t.Fatal("a second expectation replaced the original reviewed current", revision, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	requireDomainState(t, s, before)
}
