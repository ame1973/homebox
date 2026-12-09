package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
)

// One explicitly reviewed Tag projection, not a bulk repair or coverage proof.
type syncTagBackfillRequest struct {
	Tag ReviewTagProof `json:"tag"`
}

func (a *Auth) backfillSyncTag(ctx context.Context, token, grant, key string, request syncTagBackfillRequest) (ActionAck, error) {
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil || !validReviewTagProof(request.Tag) {
		return ActionAck{}, ErrDomainInput
	}
	return runDomainMutation(ctx, a, token, key, "internal_sync_tag_backfill", request, func(m *mutationTx) (ActionAck, error) {
		tag, err := loadTag(ctx, m.tx, request.Tag.ID)
		if err != nil {
			return ActionAck{}, err
		}
		if tag.Name != request.Tag.Name || tag.Revision != request.Tag.Revision {
			return ActionAck{}, ErrRevisionConflict
		}
		counter, err := readSyncClassificationCounter(ctx, m.tx, m.dataset, "tag", tag.ID)
		if err != nil {
			return ActionAck{}, err
		}
		if !counter.Valid || counter.Int64 != tag.Revision {
			return ActionAck{}, ErrDomainState
		}
		current, present, err := readSyncBackfillCurrent(ctx, m.tx, "tag", tag.ID)
		if err != nil {
			return ActionAck{}, err
		}
		if present {
			if current.revision != tag.Revision {
				return ActionAck{}, ErrDomainState
			}
			if err = validateCurrentProjectionSource(ctx, m.tx, "tag", tag.ID, tag.Revision, []byte(current.payload)); err != nil {
				return ActionAck{}, err
			}
		}
		owners, err := readReviewTagOwners(ctx, m.tx, m.dataset, tag.ID, nil)
		if err != nil {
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
		expectedTag, expectedCurrent := tag, current
		expectedCatalog, expectedWatermark := catalogRevision, watermark
		if !present {
			if expectedCatalog >= maxSafeInteger || expectedWatermark >= maxSafeInteger {
				return ActionAck{}, ErrRevisionOverflow
			}
			revision, err := m.touchBackfill("tag", tag.ID, current, present)
			if err != nil {
				return ActionAck{}, err
			}
			if revision != tag.Revision+1 {
				return ActionAck{}, ErrDomainState
			}
			payload, err := json.Marshal(tag.TagData)
			if err != nil {
				return ActionAck{}, err
			}
			expectedTag.Revision = revision
			expectedCurrent = syncBackfillCurrent{revision: revision, payload: string(payload), updated: stamp(m.now)}
			expectedCatalog++
			expectedWatermark++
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
			actualTag, err := loadTag(ctx, m.tx, tag.ID)
			if errors.Is(err, ErrNotFound) || err == nil && actualTag != expectedTag {
				return ErrDomainState
			}
			if err != nil {
				return err
			}
			actualCounter, err := readSyncClassificationCounter(ctx, m.tx, dataset, "tag", tag.ID)
			if err != nil {
				return err
			}
			if !actualCounter.Valid || actualCounter.Int64 != expectedTag.Revision {
				return ErrDomainState
			}
			actualCurrent, exists, err := readSyncBackfillCurrent(ctx, m.tx, "tag", tag.ID)
			if err != nil {
				return err
			}
			if !exists || actualCurrent != expectedCurrent {
				return ErrDomainState
			}
			if err = validateCurrentProjectionSource(ctx, m.tx, "tag", tag.ID, expectedTag.Revision, []byte(actualCurrent.payload)); err != nil {
				return err
			}
			if !present {
				if err = verifySyncFrozenUpsert(ctx, m.tx, "tag", tag.ID, expectedTag.Revision, watermark, expectedCurrent.payload, expectedCurrent.updated); err != nil {
					return err
				}
			}
			actualOwners, err := readReviewTagOwners(ctx, m.tx, dataset, tag.ID, nil)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(actualOwners, owners) {
				return ErrDomainState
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
		return ActionAck{OK: true, OperationID: m.eventID, Revision: expectedTag.Revision}, nil
	})
}
