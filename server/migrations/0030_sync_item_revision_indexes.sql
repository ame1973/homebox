-- Bound Item backfill revision checks to the selected identity without changing
-- retained change, snapshot, proof or source bytes.
CREATE INDEX idx_sync_change_item_revision
 ON sync_changes(entity_id,entity_revision DESC) WHERE entity_type='item';
CREATE INDEX idx_sync_snapshot_item_revision
 ON sync_snapshot_rows(entity_id,entity_revision DESC,snapshot_id) WHERE entity_type='item';
