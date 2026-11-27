package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"hash"
)

var errSyncSnapshotBudget = errors.New("snapshot source exceeds the selected build budget")

// These trusted limits bound source-field bytes and row count, not SQLite's
// allocations, on-disk overhead, source aggregation or transaction duration.
type syncSnapshotBuildLimits struct {
	Page     syncPageLimits
	MaxRows  int64
	MaxBytes int64
}

func (limits syncSnapshotBuildLimits) valid() bool {
	return limits.Page.valid() && limits.MaxRows >= 1 && limits.MaxRows <= maxSafeInteger &&
		limits.MaxBytes >= 1 && limits.MaxBytes <= maxSafeInteger
}

type syncSnapshotFingerprint struct {
	Rows   int64
	Bytes  int64
	Digest [sha256.Size]byte
}

type syncSnapshotDependencies struct {
	Receipt  bool
	Search   bool
	Snapshot bool
}

func readSyncSnapshotDependencies(ctx context.Context, tx *sql.Tx, secret []byte) (syncSnapshotDependencies, error) {
	var value syncSnapshotDependencies
	var err error
	if value.Receipt, err = verifyKeyedReceiptSecret(ctx, tx, secret); err != nil {
		return syncSnapshotDependencies{}, err
	}
	if value.Search, err = verifySyncSearchSigner(ctx, tx, secret); err != nil {
		return syncSnapshotDependencies{}, err
	}
	if value.Snapshot, err = verifySyncSnapshotSigner(ctx, tx, secret); err != nil {
		return syncSnapshotDependencies{}, err
	}
	return value, nil
}

// createSyncSnapshot is an internal producer, not a public bootstrap endpoint.
// It requires complete present-source coverage and rechecks exact source bytes,
// proofs, dataset and session after all trigger-capable writes. It does not prove
// removed history, file bytes, human/model provenance or retained delta history.
func (a *Auth) createSyncSnapshot(ctx context.Context, token string, limits syncSnapshotBuildLimits) (string, error) {
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil || !limits.valid() {
		return "", ErrDomainInput
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	session, err := a.loadSession(ctx, tx, token, a.now().UTC())
	if err != nil {
		return "", err
	}
	if err = requireCompleteSession(session); err != nil {
		return "", err
	}
	dependencies, err := readSyncSnapshotDependencies(ctx, tx, a.serverSecret)
	if err != nil {
		return "", err
	}
	if err = finishDomainSession(ctx, a, tx, token, session); err != nil {
		return "", err
	}
	currentDependencies, err := readSyncSnapshotDependencies(ctx, tx, a.serverSecret)
	if err != nil {
		return "", err
	}
	if currentDependencies != dependencies {
		return "", ErrAuthState
	}
	dataset, err := readSyncDataset(ctx, tx)
	if err != nil {
		return "", err
	}
	watermark, _, err := readSyncWatermark(ctx, tx, dataset.Floor)
	if err != nil {
		return "", err
	}
	total, err := verifySyncCurrentCoverage(ctx, tx)
	if err != nil {
		return "", err
	}
	if total > limits.MaxRows {
		return "", errSyncSnapshotBudget
	}
	initial, err := scanSyncSnapshotCurrent(ctx, tx, limits, nil)
	if err != nil {
		return "", err
	}
	if initial.Rows != total {
		return "", ErrDomainState
	}
	id, err := newDomainID()
	if err != nil {
		return "", err
	}
	now := a.now().UTC()
	cursor := syncSnapshotCursor{Version: 1, Scope: syncCursorScope{
		AdminID: session.Admin.ID, ServerInstanceID: dataset.Instance, DatasetEpoch: dataset.Epoch, ProjectionVersion: dataset.Version,
	}, SnapshotID: id, HighWatermark: watermark, CreatedAt: stamp(now), ExpiresAt: stamp(now.Add(syncSnapshotLifetime))}
	signed, err := encodeSyncSnapshotCursor(a, cursor)
	if err != nil {
		return "", err
	}
	if err = pinSyncSnapshotSigner(ctx, tx, a.serverSecret); err != nil {
		return "", err
	}
	if err = requireDomainRow(tx.ExecContext(ctx, `INSERT INTO sync_snapshots(id,server_instance_id,dataset_epoch,projection_version,high_watermark,created_at,expires_at,status)
 VALUES(?,?,?,?,?,?,?,'ready')`, id, dataset.Instance, dataset.Epoch, dataset.Version, watermark, cursor.CreatedAt, cursor.ExpiresAt)); err != nil {
		return "", err
	}
	captured, err := scanSyncSnapshotCurrent(ctx, tx, limits, func(ordinal int64, record syncRecord) error {
		if err := requireDomainRow(tx.ExecContext(ctx, `INSERT INTO sync_snapshot_rows(snapshot_id,ordinal,entity_type,entity_id,entity_revision,payload_json)
 VALUES(?,?,?,?,?,?)`, id, ordinal, record.EntityType, record.EntityID, record.EntityRevision, string(record.Payload))); err != nil {
			return err
		}
		proof, err := a.syncSnapshotRowProof(ctx, cursor, total, ordinal, record.EntityType, record.EntityID, record.EntityRevision, record.Payload)
		if err != nil {
			return err
		}
		return requireDomainRow(tx.ExecContext(ctx, "INSERT INTO sync_snapshot_row_proofs(snapshot_id,ordinal,proof) VALUES(?,?,?)", id, ordinal, proof[:]))
	})
	if err != nil {
		return "", err
	}
	if captured != initial {
		return "", ErrDomainState
	}
	seal, err := a.syncSnapshotManifestProof(ctx, cursor, total)
	if err != nil {
		return "", err
	}
	if err = requireDomainRow(tx.ExecContext(ctx, "INSERT INTO sync_snapshot_seals(snapshot_id,total_rows,proof) VALUES(?,?,?)", id, total, seal[:])); err != nil {
		return "", err
	}
	// No more writes after this point: each recheck observes the state left by
	// all triggers, including exact current/frozen bytes and key dependencies.
	finalDataset, err := readSyncDataset(ctx, tx)
	if err != nil {
		return "", err
	}
	finalWatermark, _, err := readSyncWatermark(ctx, tx, finalDataset.Floor)
	if err != nil {
		return "", err
	}
	if finalDataset != dataset || finalWatermark != watermark {
		return "", ErrDomainState
	}
	finalTotal, err := verifySyncCurrentCoverage(ctx, tx)
	if err != nil {
		return "", err
	}
	finalCurrent, err := scanSyncSnapshotCurrent(ctx, tx, limits, nil)
	if err != nil {
		return "", err
	}
	if finalTotal != total || finalCurrent != initial {
		return "", ErrDomainState
	}
	metadata, err := a.readSyncSnapshotScope(ctx, tx, session, signed)
	if err != nil {
		return "", err
	}
	if metadata.Cursor != cursor || metadata.TotalRows != total {
		return "", ErrDomainState
	}
	if err = a.verifySyncSnapshotSeal(ctx, tx, metadata); err != nil {
		return "", err
	}
	frozen, err := a.fingerprintSyncSnapshotRows(ctx, tx, metadata, limits)
	if err != nil {
		return "", err
	}
	if frozen != initial {
		return "", ErrDomainState
	}
	currentDependencies, err = readSyncSnapshotDependencies(ctx, tx, a.serverSecret)
	if err != nil {
		return "", err
	}
	dependencies.Snapshot = true
	if currentDependencies != dependencies {
		return "", ErrAuthState
	}
	if err = a.recheckSyncSnapshotRead(ctx, tx, token, session, cursor); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return signed, nil
}

// ponytail: stream records in key order and repeat the checks inside this one
// transaction; batch further only if measured NAS snapshot latency needs it.
func scanSyncSnapshotCurrent(ctx context.Context, tx *sql.Tx, limits syncSnapshotBuildLimits, visit func(int64, syncRecord) error) (syncSnapshotFingerprint, error) {
	rows, err := tx.QueryContext(ctx, `SELECT
 CASE WHEN length(CAST(entity_type AS BLOB))<=32 THEN entity_type END,
 CASE WHEN length(CAST(entity_id AS BLOB))<=? THEN entity_id END,entity_revision,projection_version,
 CASE WHEN length(CAST(payload_json AS BLOB))<=? THEN payload_json END
 FROM current_projections ORDER BY entity_type,entity_id`, maxSyncIdentityBytes, limits.Page.PayloadBytes)
	if err != nil {
		return syncSnapshotFingerprint{}, err
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte("homebox-sync-current-fingerprint-v1\x00"))
	var result syncSnapshotFingerprint
	var previousKind, previousID string
	for rows.Next() {
		var kind, id, payload sql.NullString
		var revision, version int64
		if err = rows.Scan(&kind, &id, &revision, &version, &payload); err != nil {
			return syncSnapshotFingerprint{}, errors.Join(err, rows.Close())
		}
		if !kind.Valid || !id.Valid || result.Rows > 0 && (kind.String < previousKind || kind.String == previousKind && id.String <= previousID) {
			return syncSnapshotFingerprint{}, errors.Join(ErrDomainState, rows.Close())
		}
		if !payload.Valid {
			return syncSnapshotFingerprint{}, errors.Join(errSyncPayloadTooLarge, rows.Close())
		}
		record := syncRecord{EntityType: kind.String, EntityID: id.String, EntityRevision: revision,
			Operation: "upsert", ProjectionVersion: version, Payload: json.RawMessage(payload.String)}
		if err = validateSyncRecord(record.EntityType, record.EntityID, record.Operation, revision, version, record.Payload); err != nil {
			return syncSnapshotFingerprint{}, errors.Join(err, rows.Close())
		}
		size := int64(len(record.EntityType) + len(record.EntityID) + len(record.Operation) + len(record.Payload))
		if size > int64(limits.Page.PageBytes) {
			return syncSnapshotFingerprint{}, errors.Join(errSyncPayloadTooLarge, rows.Close())
		}
		if result.Rows >= limits.MaxRows || size > limits.MaxBytes-result.Bytes {
			return syncSnapshotFingerprint{}, errors.Join(errSyncSnapshotBudget, rows.Close())
		}
		if err = hashSyncSnapshotRecord(ctx, digest, record); err != nil {
			return syncSnapshotFingerprint{}, errors.Join(err, rows.Close())
		}
		if visit != nil {
			if err = visit(result.Rows, record); err != nil {
				return syncSnapshotFingerprint{}, errors.Join(err, rows.Close())
			}
		}
		result.Rows++
		result.Bytes += size
		previousKind, previousID = kind.String, id.String
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return syncSnapshotFingerprint{}, err
	}
	if err = ctx.Err(); err != nil {
		return syncSnapshotFingerprint{}, err
	}
	copy(result.Digest[:], digest.Sum(nil))
	return result, nil
}

func hashSyncSnapshotRecord(ctx context.Context, digest hash.Hash, record syncRecord) error {
	writeSnapshotProofStrings(digest, record.EntityType, record.EntityID)
	writeSnapshotProofNumbers(digest, uint64(record.EntityRevision), uint64(len(record.Payload)))
	for offset := 0; offset < len(record.Payload); {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := offset + min(64<<10, len(record.Payload)-offset)
		_, _ = digest.Write(record.Payload[offset:end])
		offset = end
	}
	return ctx.Err()
}

func (a *Auth) fingerprintSyncSnapshotRows(ctx context.Context, tx *sql.Tx, metadata syncSnapshotMetadata, limits syncSnapshotBuildLimits) (syncSnapshotFingerprint, error) {
	digest := sha256.New()
	_, _ = digest.Write([]byte("homebox-sync-current-fingerprint-v1\x00"))
	var result syncSnapshotFingerprint
	for {
		metadata.Cursor.NextOrdinal = result.Rows
		records, more, err := a.readSyncSnapshotRows(ctx, tx, metadata, limits.Page)
		if err != nil {
			return syncSnapshotFingerprint{}, err
		}
		for _, record := range records {
			size := int64(len(record.EntityType) + len(record.EntityID) + len(record.Operation) + len(record.Payload))
			if result.Rows >= limits.MaxRows || size > limits.MaxBytes-result.Bytes {
				return syncSnapshotFingerprint{}, errSyncSnapshotBudget
			}
			if err = hashSyncSnapshotRecord(ctx, digest, record); err != nil {
				return syncSnapshotFingerprint{}, err
			}
			result.Rows++
			result.Bytes += size
		}
		if !more {
			break
		}
		if len(records) == 0 {
			return syncSnapshotFingerprint{}, ErrDomainState
		}
	}
	copy(result.Digest[:], digest.Sum(nil))
	return result, nil
}
