-- Check retained classification revisions by exact identity without changing
-- source, projections, historical changes or sealed snapshot bytes.
CREATE INDEX idx_sync_change_classification_revision
 ON sync_changes(entity_type,entity_id,entity_revision DESC)
 WHERE entity_type='category' OR entity_type='tag' OR entity_type='item_tag';
CREATE INDEX idx_sync_snapshot_classification_revision
 ON sync_snapshot_rows(entity_type,entity_id,entity_revision DESC,snapshot_id)
 WHERE entity_type='category' OR entity_type='tag' OR entity_type='item_tag';
