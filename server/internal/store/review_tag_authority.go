package store

import (
	"context"
	"database/sql"
	"errors"
)

type reviewTagAuthority struct {
	tag                     Tag
	membershipRevision      int64
	tagCurrent, linkCurrent syncBackfillCurrent
	tagPresent, linkPresent bool
}

// Snapshot actual membership and Tag authority independently of derived search
// text. Missing current projections remain missing; this read never repairs them.
func readReviewTagAuthority(ctx context.Context, tx *sql.Tx, itemID string) ([]reviewTagAuthority, error) {
	ids, err := queryIDs(ctx, tx, `SELECT CASE WHEN length(CAST(tag_id AS BLOB))<=512 THEN tag_id END
 FROM item_tags WHERE item_id=? ORDER BY tag_id`, itemID)
	if err != nil {
		return nil, err
	}
	result := make([]reviewTagAuthority, 0, len(ids))
	for _, id := range ids {
		tag, err := loadTag(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrDomainState
		}
		if err != nil {
			return nil, err
		}
		identity := projectionPair(itemID, id)
		value := reviewTagAuthority{tag: tag}
		err = tx.QueryRowContext(ctx, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity).
			Scan(&value.membershipRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDomainState
		}
		if err != nil {
			return nil, err
		}
		if value.membershipRevision < 1 || value.membershipRevision > maxSafeInteger {
			return nil, ErrDomainState
		}
		for _, target := range []struct {
			kind, identity string
			revision       int64
			current        *syncBackfillCurrent
			present        *bool
		}{
			{"tag", id, tag.Revision, &value.tagCurrent, &value.tagPresent},
			{"item_tag", identity, value.membershipRevision, &value.linkCurrent, &value.linkPresent},
		} {
			*target.current, *target.present, err = readSyncBackfillCurrent(ctx, tx, target.kind, target.identity)
			if err != nil {
				return nil, err
			}
			if *target.present {
				if target.current.revision != target.revision {
					return nil, ErrDomainState
				}
				if err = validateCurrentProjectionSource(ctx, tx, target.kind, target.identity, target.revision, []byte(target.current.payload)); err != nil {
					return nil, err
				}
			}
		}
		result = append(result, value)
	}
	return result, nil
}
