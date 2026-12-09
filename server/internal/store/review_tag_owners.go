package store

import (
	"context"
	"database/sql"
	"errors"
)

type reviewTagOwner struct {
	item                           Item
	membershipRevision             int64
	itemCurrent, membershipCurrent syncBackfillCurrent
	itemPresent, membershipPresent bool
}

// Snapshot every other actual owner of the selected Tag, not only the Item being
// reviewed. No missing derived projection is repaired by this read.
func readReviewTagOtherOwners(ctx context.Context, tx *sql.Tx, dataset syncDataset, itemID, tagID string) ([]reviewTagOwner, error) {
	return readReviewTagOwners(ctx, tx, dataset, tagID, &itemID)
}

// A nil exclusion includes every source membership, including invalid empty IDs.
// ponytail: materialize all owners; page the snapshot if measured scale requires it.
func readReviewTagOwners(ctx context.Context, tx *sql.Tx, dataset syncDataset, tagID string, excludeItemID *string) ([]reviewTagOwner, error) {
	query := `SELECT CASE WHEN length(CAST(item_id AS BLOB))<=512 THEN item_id END
 FROM item_tags WHERE tag_id=?`
	args := []any{tagID}
	if excludeItemID != nil {
		query += " AND item_id<>?"
		args = append(args, *excludeItemID)
	}
	ids, err := queryIDs(ctx, tx, query+" ORDER BY item_id", args...)
	if err != nil {
		return nil, err
	}
	result := make([]reviewTagOwner, 0, len(ids))
	for _, id := range ids {
		item, err := loadItem(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrDomainState
		}
		if err != nil {
			return nil, err
		}
		identity := projectionPair(id, tagID)
		itemCounter, err := readSyncItemCounter(ctx, tx, dataset, id)
		if err != nil {
			return nil, err
		}
		if !itemCounter.Valid || itemCounter.Int64 != item.Revision {
			return nil, ErrDomainState
		}
		linkCounter, err := readSyncClassificationCounter(ctx, tx, dataset, "item_tag", identity)
		if err != nil {
			return nil, err
		}
		if !linkCounter.Valid {
			return nil, ErrDomainState
		}
		value := reviewTagOwner{item: item, membershipRevision: linkCounter.Int64}
		for _, target := range []struct {
			kind, identity string
			revision       int64
			current        *syncBackfillCurrent
			present        *bool
		}{
			{"item", id, item.Revision, &value.itemCurrent, &value.itemPresent},
			{"item_tag", identity, value.membershipRevision, &value.membershipCurrent, &value.membershipPresent},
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
