-- Check each reviewed identity's retained revisions without scanning unrelated
-- history or changing any existing source, projection, proof or frozen bytes.
CREATE INDEX idx_sync_change_review_revision
 ON sync_changes(entity_id,entity_revision DESC) WHERE entity_type='ai_review';
CREATE INDEX idx_sync_snapshot_review_revision
 ON sync_snapshot_rows(entity_id,entity_revision DESC,snapshot_id) WHERE entity_type='ai_review';
