package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// MaxReviewCategoryPath bounds an explicit classification proof, not stored ancestry.
const MaxReviewCategoryPath = 1024

// ReviewCategoryProof is one explicitly reviewed Category in leaf-to-root order.
// Name and revision are both checked against actual source before applying it.
type ReviewCategoryProof struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

func validReviewCategoryPath(path []ReviewCategoryProof) bool {
	if len(path) == 0 || len(path) > MaxReviewCategoryPath {
		return false
	}
	seen := make(map[string]bool, len(path))
	for _, proof := range path {
		if !validDomainID(proof.ID) || !authString(proof.Name, 1, 200) || proof.Revision < 1 || proof.Revision > maxSafeInteger || seen[proof.ID] {
			return false
		}
		seen[proof.ID] = true
	}
	return true
}

func readReviewCategoryTarget(ctx context.Context, tx *sql.Tx, proof []ReviewCategoryProof) ([]reviewCategoryAuthority, error) {
	if !validReviewCategoryPath(proof) {
		return nil, ErrDomainInput
	}
	if _, err := loadCategory(ctx, tx, proof[0].ID); err != nil {
		return nil, err
	}
	if err := verifySyncTaxonomyCoverageEntry(ctx, tx, "category", proof[0].ID); err != nil {
		return nil, err
	}
	actual, err := readReviewCategoryAuthority(ctx, tx, &proof[0].ID)
	if err != nil {
		return nil, err
	}
	if len(actual) != len(proof) {
		return nil, ErrRevisionConflict
	}
	for i := range actual {
		if actual[i].category.ID != proof[i].ID || actual[i].category.Name != proof[i].Name || actual[i].category.Revision != proof[i].Revision {
			return nil, ErrRevisionConflict
		}
	}
	return actual, nil
}

func verifyReviewCategoryHistory(ctx context.Context, tx *sql.Tx, dataset syncDataset, paths ...[]reviewCategoryAuthority) error {
	seen := make(map[string]bool)
	for _, path := range paths {
		for _, entry := range path {
			if seen[entry.category.ID] {
				continue
			}
			seen[entry.category.ID] = true
			counter, err := readSyncClassificationCounter(ctx, tx, dataset, "category", entry.category.ID)
			if err != nil {
				return err
			}
			if !counter.Valid || counter.Int64 != entry.category.Revision {
				return ErrDomainState
			}
		}
	}
	return nil
}

// A classification change touches each old/new ancestor once. Existing missing
// ancestor projections are materialized only because their aggregate changed.
func expectedReviewCategoryPath(m *mutationTx, before []reviewCategoryAuthority, changed bool, instant string) ([]reviewCategoryAuthority, error) {
	result := slices.Clone(before)
	if !changed {
		return result, nil
	}
	for i := range result {
		value := &result[i]
		pending, ok := m.pending[projectionKey{"category", value.category.ID}]
		if !ok || pending.deleted || value.category.Revision >= maxSafeInteger || pending.revision != value.category.Revision+1 {
			return nil, ErrDomainState
		}
		payload, err := json.Marshal(value.category.CategoryData)
		if err != nil {
			return nil, err
		}
		value.category.Revision++
		value.current = syncBackfillCurrent{revision: value.category.Revision, payload: string(payload), updated: instant}
		value.present = true
	}
	return result, nil
}

type reviewCategoryAuthority struct {
	category Category
	current  syncBackfillCurrent
	present  bool
}

// Read the real leaf-to-root path, preserving each source and any current row.
// The caller separately enforces whether the selected leaf must be materialized.
func readReviewCategoryAuthority(ctx context.Context, tx *sql.Tx, id *string) ([]reviewCategoryAuthority, error) {
	return readReviewCategoryAuthorityLimit(ctx, tx, id, 0)
}

// A positive limit is an explicit proof-length boundary. Existing unbounded
// source readers pass zero and preserve their retained legacy behavior.
func readReviewCategoryAuthorityLimit(ctx context.Context, tx *sql.Tx, id *string, limit int) ([]reviewCategoryAuthority, error) {
	var result []reviewCategoryAuthority
	seen := make(map[string]bool)
	for id != nil {
		if !validDomainID(*id) || seen[*id] {
			return nil, ErrDomainState
		}
		if limit > 0 && len(result) >= limit {
			return nil, ErrRevisionConflict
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
