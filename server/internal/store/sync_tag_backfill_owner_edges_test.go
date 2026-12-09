package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestSyncTagBackfillWithholdsInvalidOwnerSourceWithoutConsumingGrant(t *testing.T) {
	for _, damage := range []string{"missing owner", "overlong owner", "overlong owner bytes", "invalid UTF-8 owner"} {
		for _, current := range []bool{false, true} {
			t.Run(damage+"/current="+map[bool]string{false: "absent", true: "present"}[current], func(t *testing.T) {
				s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
				if !current {
					execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
				}
				id := "missing-owner"
				switch damage {
				case "overlong owner":
					id = strings.Repeat("x", 129)
				case "overlong owner bytes":
					id = strings.Repeat("😀", 129)
				case "invalid UTF-8 owner":
					id = string([]byte{0xff})
				}
				if damage == "missing owner" {
					// Only this disposable fixture permits the deliberately broken FK.
					execSQL(t, s.db, "PRAGMA foreign_keys=OFF")
					_, insertErr := s.db.ExecContext(t.Context(), "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", id, proof.ID)
					_, restoreErr := s.db.ExecContext(t.Context(), "PRAGMA foreign_keys=ON")
					if err := errors.Join(insertErr, restoreErr); err != nil {
						t.Fatal(err)
					}
					if scalar[int](t, s.db, "PRAGMA foreign_keys") != 1 {
						t.Fatal("fixture did not restore foreign-key enforcement")
					}
				} else {
					execSQL(t, s.db, "INSERT INTO items(id,name,tracking_mode,created_at,updated_at) VALUES(?,'Corrupt owner','individual','2026','2026')", id)
					execSQL(t, s.db, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", id, proof.ID)
				}
				_, grant := issueGrant(t, auth, token, "tag-invalid-owner-grant")
				before := domainState(t, s)
				ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-invalid-owner-key", syncTagBackfillRequest{Tag: proof})
				if err == nil || ack != (ActionAck{}) {
					t.Fatal("invalid actual membership owner returned a successful acknowledgement", damage, ack, err)
				}
				if damage != "overlong owner bytes" && !errors.Is(err, ErrDomainState) {
					t.Fatal("invalid owner did not fail as persisted state", damage, err)
				}
				requireDomainState(t, s, before)
				if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
					t.Fatal("invalid owner consumed the reauthentication grant")
				}
			})
		}
	}
}

func TestSyncTagBackfillRejectsTagChangesDuringGrantConsumption(t *testing.T) {
	for _, damage := range []string{"source", "counter", "current added", "current changed", "current removed"} {
		t.Run(damage, func(t *testing.T) {
			s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
			if damage == "current added" {
				execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
			}
			_, grant := issueGrant(t, auth, token, "tag-grant-source-change")
			var statement string
			switch damage {
			case "source":
				statement = fmt.Sprintf("UPDATE tags SET name='Changed during grant' WHERE id='%s'", proof.ID)
			case "counter":
				statement = fmt.Sprintf("UPDATE projection_revisions SET revision=revision+1 WHERE entity_type='tag' AND entity_id='%s'", proof.ID)
			case "current added":
				statement = fmt.Sprintf(`INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 SELECT entity_type,entity_id,entity_revision,projection_json,created_at FROM sync_changes
 WHERE entity_type='tag' AND entity_id='%s' ORDER BY seq DESC LIMIT 1`, proof.ID)
			case "current changed":
				statement = fmt.Sprintf("UPDATE current_projections SET payload_json=' '||payload_json WHERE entity_type='tag' AND entity_id='%s'", proof.ID)
			case "current removed":
				statement = fmt.Sprintf("DELETE FROM current_projections WHERE entity_type='tag' AND entity_id='%s'", proof.ID)
			}
			execSQL(t, s.db, "CREATE TRIGGER tag_grant_source_change AFTER UPDATE OF consumed_at ON auth_reauth_grants BEGIN "+statement+"; END")
			before := domainState(t, s)
			ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-grant-source-key", syncTagBackfillRequest{Tag: proof})
			if !errors.Is(err, ErrDomainState) || ack != (ActionAck{}) {
				t.Fatal("changed Tag authority during grant consumption was not rejected", damage, ack, err)
			}
			requireDomainState(t, s, before)
			if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
				t.Fatal("failed Tag backfill consumed its grant")
			}
		})
	}
}

func TestSyncTagBackfillRejectsCurrentInsertedDuringRevisionAllocation(t *testing.T) {
	s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	_, grant := issueGrant(t, auth, token, "tag-counter-insert-grant")
	execSQL(t, s.db, `CREATE TRIGGER tag_counter_inserts_current AFTER UPDATE OF revision ON projection_revisions
 WHEN NEW.entity_type='tag' BEGIN
 INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 SELECT 'tag',NEW.entity_id,NEW.revision,projection_json,created_at FROM sync_changes
 WHERE entity_type='tag' AND entity_id=NEW.entity_id ORDER BY seq DESC LIMIT 1;
 END`)
	before := domainState(t, s)
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-counter-insert-key", syncTagBackfillRequest{Tag: proof})
	if !errors.Is(err, ErrDomainState) || ack != (ActionAck{}) {
		t.Fatal("revision trigger inserted an unexpected current projection", ack, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 {
		t.Fatal("failed Tag backfill consumed its grant")
	}
}

func TestSyncTagBackfillRejectsCurrentInsertedByBeforeInsertTrigger(t *testing.T) {
	s, _, auth, token, proof, _ := syncTagBackfillFixture(t)
	execSQL(t, s.db, "DELETE FROM current_projections WHERE entity_type='tag' AND entity_id=?", proof.ID)
	_, grant := issueGrant(t, auth, token, "tag-before-insert-grant")
	execSQL(t, s.db, "CREATE TABLE tag_current_once(id INTEGER PRIMARY KEY) STRICT")
	execSQL(t, s.db, "INSERT INTO tag_current_once VALUES(1)")
	execSQL(t, s.db, `CREATE TRIGGER tag_current_before_insert BEFORE INSERT ON current_projections
 WHEN NEW.entity_type='tag' AND EXISTS(SELECT 1 FROM tag_current_once) BEGIN
 DELETE FROM tag_current_once;
 INSERT INTO current_projections(entity_type,entity_id,entity_revision,projection_version,payload_json,updated_at)
 VALUES(NEW.entity_type,NEW.entity_id,NEW.entity_revision,NEW.projection_version,NEW.payload_json,NEW.updated_at); END`)
	before := domainState(t, s)
	ack, err := auth.backfillSyncTag(t.Context(), token, grant, "tag-before-insert-key", syncTagBackfillRequest{Tag: proof})
	if !errors.Is(err, ErrDomainState) || ack != (ActionAck{}) {
		t.Fatal("a row inserted by a BEFORE trigger was overwritten", ack, err)
	}
	requireDomainState(t, s, before)
	if scalar[int](t, s.db, "SELECT consumed_at IS NULL FROM auth_reauth_grants WHERE token_hash=?", authDigest(grant)) != 1 ||
		scalar[int](t, s.db, "SELECT COUNT(*) FROM tag_current_once") != 1 {
		t.Fatal("failed publication retained trigger effects or consumed the grant")
	}
}
