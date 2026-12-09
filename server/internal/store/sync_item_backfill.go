package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
)

// One explicitly reviewed Item backfill, not a complete legacy backfill job.
type syncItemBackfillRequest struct {
	ItemID       string `json:"item_id"`
	ItemRevision int64  `json:"item_revision"`
}

func (request syncItemBackfillRequest) validate() error {
	if !validDomainID(request.ItemID) {
		return ErrDomainInput
	}
	return validExpectedRevision(request.ItemRevision)
}

// Check the independent counter against retained changes and same-dataset
// snapshots before allocating a revision. This relies on a truthful floor.
func readSyncItemCounter(ctx context.Context, tx *sql.Tx, dataset syncDataset, id string) (sql.NullInt64, error) {
	if _, _, err := readSyncWatermark(ctx, tx, dataset.Floor); err != nil {
		return sql.NullInt64{}, err
	}
	var counter, historical, frozen sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT
 (SELECT revision FROM projection_revisions WHERE entity_type='item' AND entity_id=?),
 (SELECT MAX(entity_revision) FROM sync_changes WHERE entity_type='item' AND entity_id=?),
 (SELECT MAX(r.entity_revision) FROM sync_snapshot_rows r JOIN sync_snapshots s ON s.id=r.snapshot_id
  WHERE r.entity_type='item' AND r.entity_id=? AND s.server_instance_id=? AND s.dataset_epoch=? AND s.projection_version=?)`,
		id, id, id, dataset.Instance, dataset.Epoch, dataset.Version).Scan(&counter, &historical, &frozen)
	if err != nil {
		return sql.NullInt64{}, err
	}
	if counter.Valid && (counter.Int64 < 1 || counter.Int64 > maxSafeInteger) ||
		historical.Valid && (historical.Int64 < 1 || historical.Int64 > maxSafeInteger) ||
		frozen.Valid && (frozen.Int64 < 1 || frozen.Int64 > maxSafeInteger) ||
		!counter.Valid && (historical.Valid || frozen.Valid || dataset.Floor != 0) ||
		counter.Valid && historical.Valid && historical.Int64 > counter.Int64 ||
		counter.Valid && frozen.Valid && frozen.Int64 > counter.Int64 {
		return sql.NullInt64{}, ErrDomainState
	}
	return counter, nil
}

func (a *Auth) backfillSyncItem(ctx context.Context, token, grant, key string, request syncItemBackfillRequest) (ActionAck, error) {
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil {
		return ActionAck{}, ErrDomainInput
	}
	if err := request.validate(); err != nil {
		return ActionAck{}, err
	}
	return runDomainMutation(ctx, a, token, key, "internal_sync_item_backfill", request, func(m *mutationTx) (ActionAck, error) {
		item, err := itemAtRevision(ctx, m.tx, request.ItemID, request.ItemRevision)
		if err != nil {
			return ActionAck{}, err
		}
		if item.CategoryID != nil {
			if err = verifySyncTaxonomyCoverageEntry(ctx, m.tx, "category", *item.CategoryID); err != nil {
				return ActionAck{}, err
			}
		}
		counter, err := readSyncItemCounter(ctx, m.tx, m.dataset, item.ID)
		if err != nil {
			return ActionAck{}, err
		}
		if !counter.Valid || counter.Int64 != item.Revision {
			return ActionAck{}, ErrDomainState
		}
		current, present, err := readSyncBackfillCurrent(ctx, m.tx, "item", item.ID)
		if err != nil {
			return ActionAck{}, err
		}
		if present {
			if err = validateCurrentProjectionSource(ctx, m.tx, "item", item.ID, current.revision, []byte(current.payload)); err != nil {
				return ActionAck{}, err
			}
		}
		dependencies, err := readSyncSnapshotDependencies(ctx, m.tx, a.serverSecret)
		if err != nil {
			return ActionAck{}, err
		}
		if dependencies != (syncSnapshotDependencies{Receipt: m.receiptPinned, Search: m.searchSignerPinned, Snapshot: m.snapshotSignerPinned}) {
			return ActionAck{}, ErrAuthState
		}
		watermark, _, err := readSyncWatermark(ctx, m.tx, m.dataset.Floor)
		if err != nil {
			return ActionAck{}, err
		}
		payload, err := json.Marshal(item.ItemData)
		if err != nil {
			return ActionAck{}, err
		}
		if err = a.consumeSyncBackfillGrant(m, token, grant); err != nil {
			return ActionAck{}, err
		}
		revision := item.Revision
		if !present {
			revision, err = m.touchBackfill("item", item.ID, current, present)
			if err != nil {
				return ActionAck{}, err
			}
		}
		m.finalChecks = append(m.finalChecks, func() error {
			dataset, err := readSyncDataset(ctx, m.tx)
			if err != nil {
				return err
			}
			if dataset != m.dataset {
				return ErrDomainState
			}
			counter, err := readSyncItemCounter(ctx, m.tx, dataset, item.ID)
			if err != nil {
				return err
			}
			if !counter.Valid || counter.Int64 != revision {
				return ErrDomainState
			}
			expectedItem := item
			expectedItem.Revision = revision
			actualItem, err := loadItem(ctx, m.tx, item.ID)
			if errors.Is(err, ErrNotFound) || err == nil && !reflect.DeepEqual(actualItem, expectedItem) {
				return ErrDomainState
			}
			if err != nil {
				return err
			}
			if item.CategoryID != nil {
				if err = verifySyncTaxonomyCoverageEntry(ctx, m.tx, "category", *item.CategoryID); err != nil {
					return err
				}
			}
			actual, exists, err := readSyncBackfillCurrent(ctx, m.tx, "item", item.ID)
			if err != nil {
				return err
			}
			if !exists || actual.revision != revision || present && actual != current ||
				!present && (actual.payload != string(payload) || actual.updated != stamp(m.now)) {
				return ErrDomainState
			}
			if err = validateCurrentProjectionSource(ctx, m.tx, "item", item.ID, revision, []byte(actual.payload)); err != nil {
				return err
			}
			if !present {
				if err = verifySyncFrozenUpsert(ctx, m.tx, "item", item.ID, revision, watermark, string(payload), stamp(m.now)); err != nil {
					return err
				}
			}
			actualDependencies, err := readSyncSnapshotDependencies(ctx, m.tx, a.serverSecret)
			if err != nil {
				return err
			}
			if actualDependencies != dependencies {
				return ErrAuthState
			}
			return nil
		})
		return ActionAck{OK: true, OperationID: m.eventID, Revision: revision}, nil
	})
}

// The current and newly frozen payload must both remain exact after audit and
// session activity; a retained revision may never acquire a second change here.
func verifySyncFrozenUpsert(ctx context.Context, tx *sql.Tx, kind, id string, revision, watermark int64, expected, created string) error {
	if kind != "item" && kind != "ai_review" && kind != "category" && kind != "tag" && kind != "item_tag" {
		return ErrDomainState
	}
	// Keep the allowlisted kind literal so SQLite can use Item/Review partial indexes.
	rows, err := tx.QueryContext(ctx, `SELECT seq,operation,
 CASE WHEN length(CAST(projection_json AS BLOB))<=? THEN projection_json END,
 CASE WHEN length(CAST(created_at AS BLOB))<=35 THEN created_at END
 FROM sync_changes WHERE entity_type='`+kind+`' AND entity_id=? AND entity_revision=? ORDER BY seq LIMIT 2`, maxSyncPageBytes, id, revision)
	if err != nil {
		return err
	}
	if !rows.Next() {
		if err = errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return ErrDomainState
	}
	var seq int64
	var operation string
	var payload, instant sql.NullString
	if err = rows.Scan(&seq, &operation, &payload, &instant); err != nil {
		return errors.Join(err, rows.Close())
	}
	if seq <= watermark || operation != "upsert" || !payload.Valid || payload.String != expected || !instant.Valid || instant.String != created || rows.Next() {
		return errors.Join(ErrDomainState, rows.Err(), rows.Close())
	}
	return errors.Join(rows.Err(), rows.Close())
}
