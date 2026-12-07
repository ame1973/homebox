package store

import (
	"context"
	"database/sql"
)

// Classification revisions may not trail retained changes or same-dataset
// snapshots. A missing pair counter can be initialized only before retention and
// without retained history; this relies on an honest retention floor.
func readSyncClassificationCounter(ctx context.Context, tx *sql.Tx, dataset syncDataset, kind, identity string) (sql.NullInt64, error) {
	if kind != "category" && kind != "tag" && kind != "item_tag" || !validProjectionIdentity(kind, identity) {
		return sql.NullInt64{}, ErrDomainState
	}
	if _, _, err := readSyncWatermark(ctx, tx, dataset.Floor); err != nil {
		return sql.NullInt64{}, err
	}
	var counter, historical, frozen sql.NullInt64
	// The allowlisted literal permits the classification partial indexes.
	err := tx.QueryRowContext(ctx, `SELECT
 (SELECT revision FROM projection_revisions WHERE entity_type='`+kind+`' AND entity_id=?),
 (SELECT MAX(entity_revision) FROM sync_changes WHERE entity_type='`+kind+`' AND entity_id=?),
 (SELECT MAX(r.entity_revision) FROM sync_snapshot_rows r JOIN sync_snapshots s ON s.id=r.snapshot_id
  WHERE r.entity_type='`+kind+`' AND r.entity_id=? AND s.server_instance_id=? AND s.dataset_epoch=? AND s.projection_version=?)`,
		identity, identity, identity, dataset.Instance, dataset.Epoch, dataset.Version).Scan(&counter, &historical, &frozen)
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
