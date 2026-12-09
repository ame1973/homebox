package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const maxSafeInteger int64 = 9007199254740991
const domainReplyLifetime = 30 * 24 * time.Hour

var (
	ErrDomainInput          = errors.New("domain input is outside contract bounds")
	ErrDomainState          = errors.New("persisted domain state is invalid")
	ErrNotFound             = errors.New("resource does not exist")
	ErrPreconditionRequired = errors.New("a current resource revision is required")
	ErrRevisionConflict     = errors.New("resource revision changed")
	ErrRevisionOverflow     = errors.New("safe revision or sequence limit reached")
	ErrIdempotencyExpired   = errors.New("idempotency acknowledgement expired; review and use a new key")
)

type projectionKey struct{ kind, id string }

type pendingProjection struct {
	revision int64
	deleted  bool
	prior    *backfillProjectionPrior
}

// An explicitly reviewed backfill must not overwrite a current projection that
// changed after the source read. Ordinary domain mutations have no such guard.
type backfillProjectionPrior struct {
	current syncBackfillCurrent
	present bool
}

// mutationTx is private to authoritative domain services. One identity receives
// one revision/change per transaction; payloads are built from the final SQL state.
// Authentication must use its independently keyed credential fingerprint instead.
type mutationTx struct {
	ctx                  context.Context
	tx                   *sql.Tx
	auth                 *Auth
	dataset              syncDataset
	now                  time.Time
	eventID              string
	reason               string
	note                 string
	pending              map[projectionKey]pendingProjection
	finalChecks          []func() error
	searchProofChecks    []func() error
	receiptPinned        bool
	searchSignerPinned   bool
	snapshotSignerPinned bool
}

type domainResult interface{ validateDomainResult() error }

// Keep the exact receipt and audit snapshot through the last transaction write.
type domainReply struct {
	body, created, expires                                         string
	eventID, eventAdmin, eventEpoch, eventOperation, eventOccurred string
	eventReason, eventNote                                         string
}

// runDomainMutation never returns a successful result before COMMIT. Domain keys
// bind the administrator and dataset epoch, not a particular login session. An
// active, completed session is still required before reading any frozen reply.
func runDomainMutation[T domainResult](ctx context.Context, a *Auth, token, key, operation string, request any, apply func(*mutationTx) (T, error)) (T, error) {
	return runDomainMutationWithFinalCheck(ctx, a, token, key, operation, request, apply, nil)
}

// The optional check also runs for a frozen reply after session activity.
func runDomainMutationWithFinalCheck[T domainResult](ctx context.Context, a *Auth, token, key, operation string, request any, apply func(*mutationTx) (T, error), check func() error) (T, error) {
	var zero T
	if !authString(key, 8, 128) {
		return zero, ErrDomainInput
	}
	mediaRequest, keyed := request.(mediaUploadReceiptRequest)
	if (operation == "post_media") != keyed || (keyed && !validMediaDigest(mediaRequest.RawFileMAC)) {
		return zero, ErrDomainInput
	}
	requestJSON, err := json.Marshal(request)
	if err != nil {
		return zero, err
	}
	fingerprint := authDigest(operation + "\x00" + string(requestJSON))
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	now := a.now().UTC()
	session, err := a.loadSession(ctx, tx, token, now)
	if err != nil {
		return zero, err
	}
	if err = requireCompleteSession(session); err != nil {
		return zero, err
	}
	var epoch string
	if err = tx.QueryRowContext(ctx, "SELECT dataset_epoch FROM sync_state WHERE singleton=1").Scan(&epoch); err != nil {
		return zero, err
	}
	scopedKey := domainReplyKey(session.Admin.ID, epoch, key)
	var secretPinned bool
	if keyed {
		secretPinned, err = verifyKeyedReceiptSecret(ctx, tx, a.serverSecret)
		if err != nil {
			return zero, err
		}
	}
	reply, err := readDomainReply(ctx, tx, scopedKey, operation, fingerprint, now)
	if err != nil {
		return zero, err
	}
	var result T
	var finalChecks, searchProofChecks []func() error
	var newKeyed, expectedSnapshotSigner bool
	if reply.body != "" {
		if keyed && !secretPinned {
			return zero, ErrDomainState
		}
		if reply.eventAdmin != session.Admin.ID || reply.eventEpoch != epoch || reply.eventOperation != operation {
			return zero, ErrDomainState
		}
		decoder := json.NewDecoder(strings.NewReader(reply.body))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&result); err != nil {
			return zero, ErrDomainState
		}
		if err = result.validateDomainResult(); err != nil {
			return zero, err
		}
	} else {
		eventID, err := newDomainID()
		if err != nil {
			return zero, err
		}
		initialDataset, err := readSyncDataset(ctx, tx)
		if err != nil {
			return zero, err
		}
		if initialDataset.Epoch != epoch {
			return zero, ErrDomainState
		}
		var receiptPinned, searchSignerPinned, snapshotSignerPinned bool
		if err = tx.QueryRowContext(ctx, `SELECT
 (SELECT EXISTS(SELECT 1 FROM auth_keyed_receipt_secret WHERE singleton=1)),
 (SELECT EXISTS(SELECT 1 FROM sync_search_signer WHERE singleton=1)),
 (SELECT EXISTS(SELECT 1 FROM sync_snapshot_signer WHERE singleton=1))`).Scan(&receiptPinned, &searchSignerPinned, &snapshotSignerPinned); err != nil {
			return zero, err
		}
		m := &mutationTx{ctx: ctx, tx: tx, auth: a, dataset: initialDataset, now: now, eventID: eventID,
			pending: make(map[projectionKey]pendingProjection), receiptPinned: receiptPinned, searchSignerPinned: searchSignerPinned, snapshotSignerPinned: snapshotSignerPinned}
		if keyed {
			newKeyed, expectedSnapshotSigner = true, snapshotSignerPinned
		}
		result, err = apply(m)
		if err != nil {
			return zero, err
		}
		if err = result.validateDomainResult(); err != nil {
			return zero, err
		}
		if keyed && !secretPinned {
			err = requireDomainRow(tx.ExecContext(ctx, "INSERT INTO auth_keyed_receipt_secret(singleton,key_proof) VALUES(1,?)", keyedReceiptSecretProof(a.serverSecret)))
			if err != nil {
				return zero, err
			}
			m.receiptPinned = true
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return zero, err
		}
		if err = m.flush(); err != nil {
			return zero, err
		}
		err = requireDomainRow(tx.ExecContext(ctx, `INSERT INTO api_idempotency(key,operation,request_sha256,response_status,response_json,created_at,expires_at)
 VALUES(?,?,?,200,?,?,?)`, scopedKey, operation, fingerprint, string(encoded), stamp(now), stamp(now.Add(domainReplyLifetime))))
		if err != nil {
			return zero, err
		}
		err = requireDomainRow(tx.ExecContext(ctx, `INSERT INTO mutation_events(id,admin_id,dataset_epoch,operation,idempotency_key,occurred_at,reason,result_json,note)
 VALUES(?,?,?,?,?,?,?,?,?)`, eventID, session.Admin.ID, epoch, operation, scopedKey, stamp(now), m.reason, string(encoded), m.note))
		if err != nil {
			return zero, err
		}
		reply = domainReply{
			body: string(encoded), created: stamp(now), expires: stamp(now.Add(domainReplyLifetime)),
			eventID: eventID, eventAdmin: session.Admin.ID, eventEpoch: epoch, eventOperation: operation,
			eventOccurred: stamp(now), eventReason: m.reason, eventNote: m.note,
		}
		finalChecks, searchProofChecks = m.finalChecks, m.searchProofChecks
	}
	if check != nil {
		finalChecks = append(finalChecks, check)
	}
	if err = finishDomainSession(ctx, a, tx, token, session); err != nil {
		return zero, err
	}
	// Cross-resource checks run after the last mandatory SQL write, so a late
	// trigger cannot publish a stale current/frozen result as a successful reply.
	for _, check := range finalChecks {
		if err = check(); err != nil {
			return zero, err
		}
	}
	if len(finalChecks) > 0 {
		if _, err = checkDomainSession(ctx, a, tx, token, session, a.now().UTC()); err != nil {
			return zero, err
		}
	}
	if keyed {
		var pinned bool
		pinned, err = verifyKeyedReceiptSecret(ctx, tx, a.serverSecret)
		if err != nil {
			return zero, err
		}
		if !pinned {
			return zero, ErrDomainState
		}
	}
	// Session or audit triggers must not turn a committed write or replay into a
	// different, missing, shortened or extended original-key acknowledgement.
	finalReply, err := readDomainReply(ctx, tx, scopedKey, operation, fingerprint, now)
	if errors.Is(err, ErrIdempotencyConflict) || errors.Is(err, ErrIdempotencyExpired) || errors.Is(err, ErrDomainState) {
		return zero, ErrDomainState
	}
	if err != nil {
		return zero, err
	}
	if finalReply != reply {
		return zero, ErrDomainState
	}
	if check != nil {
		if err = check(); err != nil {
			return zero, err
		}
	}
	// Search provenance must still match after every optional final callback.
	for _, check := range searchProofChecks {
		if err = check(); err != nil {
			return zero, err
		}
	}
	if len(searchProofChecks) > 0 {
		if _, err = checkDomainSession(ctx, a, tx, token, session, a.now().UTC()); err != nil {
			return zero, err
		}
		lastReply, err := readDomainReply(ctx, tx, scopedKey, operation, fingerprint, now)
		if errors.Is(err, ErrIdempotencyConflict) || errors.Is(err, ErrIdempotencyExpired) || errors.Is(err, ErrDomainState) {
			return zero, ErrDomainState
		}
		if err != nil {
			return zero, err
		}
		if lastReply != reply {
			return zero, ErrDomainState
		}
	}
	// New keyed commands must preserve the independent snapshot dependency.
	// Frozen receipt replay deliberately does not depend on current snapshots.
	if newKeyed {
		pinned, err := verifySyncSnapshotSigner(ctx, tx, a.serverSecret)
		if err != nil {
			return zero, err
		}
		if pinned != expectedSnapshotSigner {
			return zero, ErrAuthState
		}
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return result, nil
}

func domainReplyKey(adminID, epoch, key string) string {
	// Length-delimited JSON avoids ambiguous concatenation of imported identifiers.
	encoded, _ := json.Marshal([]string{adminID, epoch, key})
	return authDigest("domain\x00" + string(encoded))
}

func readDomainReply(ctx context.Context, tx *sql.Tx, key, operation, fingerprint string, now time.Time) (domainReply, error) {
	var reply domainReply
	var storedOperation, storedFingerprint string
	var body, eventBody sql.NullString
	var status sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT i.operation,i.request_sha256,i.response_status,i.response_json,i.created_at,i.expires_at,e.result_json,
 COALESCE(e.id,''),COALESCE(e.admin_id,''),COALESCE(e.dataset_epoch,''),COALESCE(e.operation,''),COALESCE(e.occurred_at,''),COALESCE(e.reason,''),COALESCE(e.note,'')
 FROM api_idempotency i LEFT JOIN mutation_events e ON e.idempotency_key=i.key WHERE i.key=?`, key).
		Scan(&storedOperation, &storedFingerprint, &status, &body, &reply.created, &reply.expires, &eventBody,
			&reply.eventID, &reply.eventAdmin, &reply.eventEpoch, &reply.eventOperation, &reply.eventOccurred, &reply.eventReason, &reply.eventNote)
	if errors.Is(err, sql.ErrNoRows) {
		return domainReply{}, nil
	}
	if err != nil {
		return domainReply{}, err
	}
	if storedOperation != operation || subtle.ConstantTimeCompare([]byte(storedFingerprint), []byte(fingerprint)) != 1 {
		return domainReply{}, ErrIdempotencyConflict
	}
	start, err1 := time.Parse(time.RFC3339Nano, reply.created)
	end, err2 := time.Parse(time.RFC3339Nano, reply.expires)
	if err1 != nil || err2 != nil || !end.After(start) || now.Before(start) {
		return domainReply{}, ErrDomainState
	}
	// Keep the claim even after expiry. Never turn a long-delayed retry into a
	// second inventory/financial write by deleting or reusing an expired key.
	if !now.Before(end) {
		return domainReply{}, ErrIdempotencyExpired
	}
	if !status.Valid || status.Int64 != 200 || !body.Valid || !json.Valid([]byte(body.String)) || body.String == "null" || !eventBody.Valid || body.String != eventBody.String {
		return domainReply{}, ErrDomainState
	}
	reply.body = body.String
	return reply, nil
}

func checkDomainSession(ctx context.Context, a *Auth, tx *sql.Tx, token string, initial AuthSession, now time.Time) (AuthSession, error) {
	current, err := a.loadSession(ctx, tx, token, now)
	if err != nil {
		return AuthSession{}, err
	}
	if err = requireCompleteSession(current); err != nil {
		return AuthSession{}, err
	}
	if current.ID != initial.ID || current.Admin != initial.Admin {
		return AuthSession{}, ErrAuthentication
	}
	return current, nil
}

func finishDomainSession(ctx context.Context, a *Auth, tx *sql.Tx, token string, initial AuthSession) error {
	now := a.now().UTC()
	current, err := checkDomainSession(ctx, a, tx, token, initial, now)
	if err != nil {
		return err
	}
	if err = requireDomainRow(tx.ExecContext(ctx, "UPDATE sessions SET last_seen_at=? WHERE id=?", stamp(now), current.ID)); err != nil {
		return err
	}
	// Session-activity triggers or expiry during the write cannot authorize a
	// result using the preceding snapshot. This final read performs no writes.
	_, err = checkDomainSession(ctx, a, tx, token, initial, a.now().UTC())
	return err
}

// Mandatory single-row writes must not silently succeed after RAISE(IGNORE).
// Zero-row cache deletion is different and deliberately does not use this guard.
func requireDomainRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrDomainState
	}
	return nil
}

func readDomain[T any](ctx context.Context, a *Auth, token string, read func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	session, err := a.loadSession(ctx, tx, token, a.now().UTC())
	if err != nil {
		return zero, err
	}
	if err = requireCompleteSession(session); err != nil {
		return zero, err
	}
	result, err := read(tx)
	if err != nil {
		return zero, err
	}
	if err = finishDomainSession(ctx, a, tx, token, session); err != nil {
		return zero, err
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return result, nil
}

// readDomainAfterActivity reads only after the session-activity write and checks
// the same completed session again before COMMIT. An activity trigger therefore
// cannot make a returned live source predate its own write.
func readDomainAfterActivity[T any](ctx context.Context, a *Auth, token string, read func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil {
		return zero, ErrDomainInput
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	session, err := a.loadSession(ctx, tx, token, a.now().UTC())
	if err != nil {
		return zero, err
	}
	if err = requireCompleteSession(session); err != nil {
		return zero, err
	}
	if err = finishDomainSession(ctx, a, tx, token, session); err != nil {
		return zero, err
	}
	value, err := read(tx)
	if err != nil {
		return zero, err
	}
	if _, err = checkDomainSession(ctx, a, tx, token, session, a.now().UTC()); err != nil {
		return zero, err
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}

func (m *mutationTx) touch(kind, id string, deleted bool) (int64, error) {
	if !validProjectionIdentity(kind, id) {
		return 0, ErrDomainInput
	}
	key := projectionKey{kind, id}
	if pending, ok := m.pending[key]; ok {
		pending.deleted = deleted
		m.pending[key] = pending
		return pending.revision, nil
	}
	var revision int64
	err := m.tx.QueryRowContext(m.ctx, `INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES(?,?,1)
 ON CONFLICT(entity_type,entity_id) DO UPDATE SET revision=revision+1 WHERE revision BETWEEN 1 AND ? RETURNING revision`,
		kind, id, maxSafeInteger-1).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrRevisionOverflow
	}
	if err != nil {
		return 0, err
	}
	m.pending[key] = pendingProjection{revision: revision, deleted: deleted}
	return revision, nil
}

func (m *mutationTx) touchBackfill(kind, id string, current syncBackfillCurrent, present bool) (int64, error) {
	revision, err := m.touch(kind, id, false)
	if err != nil {
		return 0, err
	}
	key := projectionKey{kind, id}
	pending := m.pending[key]
	if pending.prior != nil {
		return 0, ErrDomainState
	}
	pending.prior = &backfillProjectionPrior{current: current, present: present}
	m.pending[key] = pending
	return revision, nil
}

func (m *mutationTx) writeCurrentProjection(key projectionKey, pending pendingProjection, payload string) error {
	instant := stamp(m.now)
	if pending.prior == nil {
		return requireDomainRow(m.tx.ExecContext(m.ctx, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES(?,?,?,?,?) ON CONFLICT(entity_type,entity_id) DO UPDATE SET entity_revision=excluded.entity_revision,
 payload_json=excluded.payload_json,updated_at=excluded.updated_at`, key.kind, key.id, pending.revision, payload, instant))
	}
	if !pending.prior.present {
		// A conflicting row, including one inserted by a BEFORE INSERT trigger,
		// must not be overwritten or treated as a successful publication.
		return requireDomainRow(m.tx.ExecContext(m.ctx, `INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at)
 VALUES(?,?,?,?,?) ON CONFLICT(entity_type,entity_id) DO NOTHING`, key.kind, key.id, pending.revision, payload, instant))
	}
	previous := pending.prior.current
	return requireDomainRow(m.tx.ExecContext(m.ctx, `UPDATE current_projections SET entity_revision=?,payload_json=?,updated_at=?
 WHERE entity_type=? AND entity_id=? AND entity_revision=? AND projection_version=1
 AND CAST(payload_json AS BLOB)=CAST(? AS BLOB) AND CAST(updated_at AS BLOB)=CAST(? AS BLOB)`,
		pending.revision, payload, instant, key.kind, key.id, previous.revision, previous.payload, previous.updated))
}

func (m *mutationTx) flush() error {
	keys := make([]projectionKey, 0, len(m.pending))
	for key := range m.pending {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].kind != keys[j].kind {
			return keys[i].kind < keys[j].kind
		}
		return keys[i].id < keys[j].id
	})
	for _, key := range keys {
		pending := m.pending[key]
		operation := "upsert"
		var payload any
		var encoded []byte
		if pending.deleted {
			operation = "delete"
			if _, err := m.tx.ExecContext(m.ctx, "DELETE FROM current_projections WHERE entity_type=? AND entity_id=?", key.kind, key.id); err != nil {
				return err
			}
		} else {
			var err error
			encoded, err = m.projectionPayload(key)
			if err != nil {
				return err
			}
			text := string(encoded)
			payload = text
			if err = m.writeCurrentProjection(key, pending, text); err != nil {
				return err
			}
		}
		inserted, err := m.tx.ExecContext(m.ctx, `INSERT INTO sync_changes(entity_type,entity_id,operation,entity_revision,projection_json,created_at)
 VALUES(?,?,?,?,?,?)`, key.kind, key.id, operation, pending.revision, payload, stamp(m.now))
		if err = requireDomainRow(inserted, err); err != nil {
			return err
		}
		seq, err := inserted.LastInsertId()
		if err != nil {
			return err
		}
		if seq < 1 || seq > maxSafeInteger {
			return ErrRevisionOverflow
		}
		if key.kind == "search_doc" && !pending.deleted {
			if err = m.stageSearchProof(key.id, pending.revision, seq, encoded); err != nil {
				return err
			}
		}
	}
	if len(keys) > 0 {
		var revision int64
		err := m.tx.QueryRowContext(m.ctx, `UPDATE data_revision SET revision=revision+1
 WHERE scope='catalog' AND revision BETWEEN 0 AND ? RETURNING revision`, maxSafeInteger-1).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRevisionOverflow
		}
		return err
	}
	return nil
}

func newDomainID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[:4], value[4:6], value[6:8], value[8:10], value[10:]), nil
}
