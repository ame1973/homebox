package store

import (
	"context"
	"database/sql"
	"errors"
)

type reviewCategoryAuthority struct {
	category Category
	current  syncBackfillCurrent
	present  bool
}

// Read the real leaf-to-root path, preserving each source and any current row.
// The caller separately enforces whether the selected leaf must be materialized.
func readReviewCategoryAuthority(ctx context.Context, tx *sql.Tx, id *string) ([]reviewCategoryAuthority, error) {
	var result []reviewCategoryAuthority
	seen := make(map[string]bool)
	for id != nil {
		if !validDomainID(*id) || seen[*id] {
			return nil, ErrDomainState
		}
		seen[*id] = true
		category, err := loadCategory(ctx, tx, *id)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrDomainState
		}
		if err != nil {
			return nil, err
		}
		current, present, err := readSyncBackfillCurrent(ctx, tx, "category", category.ID)
		if err != nil {
			return nil, err
		}
		if present {
			if current.revision != category.Revision {
				return nil, ErrDomainState
			}
			if err = validateCurrentProjectionSource(ctx, tx, "category", category.ID, category.Revision, []byte(current.payload)); err != nil {
				return nil, err
			}
		}
		result = append(result, reviewCategoryAuthority{category: category, current: current, present: present})
		id = category.ParentID
	}
	return result, nil
}
