package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
)

// A private, explicitly reviewed Category-path backfill, not a sync job or a
// certificate of complete source, deletion history or snapshot coverage.
type syncCategoryBackfillRequest struct {
	Path []ReviewCategoryProof `json:"path"`
}

func (a *Auth) backfillSyncCategory(ctx context.Context, token, grant, key string, request syncCategoryBackfillRequest) (ActionAck, error) {
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil || len(request.Path) == 0 || len(request.Path) > MaxReviewCategoryPath {
		return ActionAck{}, ErrDomainInput
	}
	// Copy the reviewed proof before validation, fingerprinting and clock reads.
	// Concurrent writes by the caller still require caller synchronization.
	request.Path = slices.Clone(request.Path)
	if !validReviewCategoryPath(request.Path) {
		return ActionAck{}, ErrDomainInput
	}
	return runDomainMutation(ctx, a, token, key, "internal_sync_category_backfill", request, func(m *mutationTx) (ActionAck, error) {
		if _, err := loadCategory(ctx, m.tx, request.Path[0].ID); err != nil {
			return ActionAck{}, err
		}
		before, err := readReviewCategoryAuthorityLimit(ctx, m.tx, &request.Path[0].ID, len(request.Path))
		if err != nil {
			return ActionAck{}, err
		}
		if len(before) != len(request.Path) {
			return ActionAck{}, ErrRevisionConflict
		}
		missing := false
		for index, entry := range before {
			proof := request.Path[index]
			if entry.category.ID != proof.ID || entry.category.Name != proof.Name || entry.category.Revision != proof.Revision {
				return ActionAck{}, ErrRevisionConflict
			}
			missing = missing || !entry.present
		}
		if err = verifyReviewCategoryHistory(ctx, m.tx, m.dataset, before); err != nil {
			return ActionAck{}, err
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
		var catalogRevision int64
		if err = m.tx.QueryRowContext(ctx, "SELECT revision FROM data_revision WHERE scope='catalog'").Scan(&catalogRevision); errors.Is(err, sql.ErrNoRows) || err == nil && (catalogRevision < 0 || catalogRevision > maxSafeInteger) {
			return ActionAck{}, ErrDomainState
		} else if err != nil {
			return ActionAck{}, err
		}
		if err = a.consumeSyncBackfillGrant(m, token, grant); err != nil {
			return ActionAck{}, err
		}
		if missing {
			for _, entry := range before {
				if _, err = m.touchBackfill("category", entry.category.ID, entry.current, entry.present); err != nil {
					return ActionAck{}, err
				}
			}
		}
		expected, err := expectedReviewCategoryPath(m, before, missing, stamp(m.now))
		if err != nil {
			return ActionAck{}, err
		}
		expectedCatalog, expectedWatermark := catalogRevision, watermark
		if missing {
			if expectedCatalog >= maxSafeInteger || expectedWatermark > maxSafeInteger-int64(len(before)) {
				return ActionAck{}, ErrRevisionOverflow
			}
			expectedCatalog++
			expectedWatermark += int64(len(before))
		}
		m.finalChecks = append(m.finalChecks, func() error {
			dataset, err := readSyncDataset(ctx, m.tx)
			if err != nil {
				return err
			}
			if dataset != m.dataset {
				return ErrDomainState
			}
			actualWatermark, _, err := readSyncWatermark(ctx, m.tx, dataset.Floor)
			if err != nil {
				return err
			}
			if actualWatermark != expectedWatermark {
				return ErrDomainState
			}
			actual, err := readReviewCategoryAuthorityLimit(ctx, m.tx, &request.Path[0].ID, len(request.Path))
			if errors.Is(err, ErrRevisionConflict) {
				return ErrDomainState
			}
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(actual, expected) {
				return ErrDomainState
			}
			if err = verifyReviewCategoryHistory(ctx, m.tx, dataset, actual); err != nil {
				return err
			}
			if missing {
				for _, entry := range expected {
					if err = verifySyncFrozenUpsert(ctx, m.tx, "category", entry.category.ID, entry.category.Revision, watermark, entry.current.payload, entry.current.updated); err != nil {
						return err
					}
				}
			}
			var actualCatalog int64
			if err = m.tx.QueryRowContext(ctx, "SELECT revision FROM data_revision WHERE scope='catalog'").Scan(&actualCatalog); errors.Is(err, sql.ErrNoRows) || err == nil && actualCatalog != expectedCatalog {
				return ErrDomainState
			} else if err != nil {
				return err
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
		return ActionAck{OK: true, OperationID: m.eventID, Revision: expected[0].category.Revision}, nil
	})
}
