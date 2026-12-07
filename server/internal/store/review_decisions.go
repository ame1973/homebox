package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
)

// ReviewDecision carries the Item proof actually reviewed alongside the candidate.
// A classification application also requires an explicitly reviewed target.
type ReviewDecision struct {
	Action         string                `json:"action"`
	CorrectedValue *string               `json:"corrected_value,omitempty"`
	ItemRevision   int64                 `json:"item_revision"`
	CategoryPath   []ReviewCategoryProof `json:"category_path,omitempty"`
	TagTarget      *ReviewTagProof       `json:"tag_target,omitempty"`
}

// Decide records one explicit review and publishes its derived search in the same
// transaction. Original-key reconciliation is not an automatic retry or replay.
func (reviews *Reviews) Decide(ctx context.Context, token, key, id string, revision int64, input ReviewDecision) (Review, error) {
	if ctx == nil || reviews == nil || reviews.auth == nil || reviews.auth.store == nil || reviews.auth.store.db == nil || !validDomainID(id) {
		return Review{}, ErrDomainInput
	}
	if len(input.CategoryPath) > MaxReviewCategoryPath {
		return Review{}, ErrDomainInput
	}
	input.CorrectedValue = snapshotPurchaseString(input.CorrectedValue)
	input.CategoryPath = slices.Clone(input.CategoryPath)
	if input.TagTarget != nil {
		target := *input.TagTarget
		input.TagTarget = &target
	}
	if input.CategoryPath != nil && !validReviewCategoryPath(input.CategoryPath) ||
		input.TagTarget != nil && !validReviewTagProof(*input.TagTarget) ||
		input.Action == "reject" && (input.CategoryPath != nil || input.TagTarget != nil) ||
		input.CategoryPath != nil && input.TagTarget != nil {
		return Review{}, ErrDomainInput
	}
	if err := validExpectedRevision(revision); err != nil {
		return Review{}, err
	}
	if err := validExpectedRevision(input.ItemRevision); err != nil {
		return Review{}, err
	}
	if input.Action != "accept" && input.Action != "correct" && input.Action != "reject" ||
		input.Action == "correct" && (input.CorrectedValue == nil || !authString(*input.CorrectedValue, 1, 10000)) ||
		input.Action != "correct" && input.CorrectedValue != nil {
		return Review{}, ErrDomainInput
	}
	request := struct {
		ID       string         `json:"id"`
		Revision int64          `json:"revision"`
		Input    ReviewDecision `json:"input"`
	}{id, revision, input}
	return runDomainMutation(ctx, reviews.auth, token, key, "patch_ai_reviews_id", request, func(m *mutationTx) (Review, error) {
		before, err := loadReview(ctx, m.tx, id)
		if err != nil {
			return Review{}, err
		}
		if before.Revision != revision {
			return Review{}, ErrRevisionConflict
		}
		switch before.FieldKey {
		case "keyword", "specification", "title", "brand", "model":
			if input.CategoryPath != nil || input.TagTarget != nil {
				return Review{}, ErrDomainInput
			}
		case "category":
			if input.TagTarget != nil || input.Action != "reject" && len(input.CategoryPath) == 0 {
				return Review{}, ErrDomainInput
			}
		case "tag":
			if input.CategoryPath != nil || input.Action != "reject" && input.TagTarget == nil {
				return Review{}, ErrDomainInput
			}
		default:
			return Review{}, ErrDomainInput
		}
		item, err := itemAtRevision(ctx, m.tx, before.ItemID, input.ItemRevision)
		if err != nil {
			return Review{}, err
		}
		if item.CategoryID != nil {
			if err = verifySyncTaxonomyCoverageEntry(ctx, m.tx, "category", *item.CategoryID); err != nil {
				return Review{}, err
			}
		}
		categories, err := readReviewCategoryAuthority(ctx, m.tx, item.CategoryID)
		if err != nil {
			return Review{}, err
		}
		previousCategory := snapshotPurchaseString(item.CategoryID)
		var targetCategories []reviewCategoryAuthority
		if before.FieldKey == "category" && input.Action != "reject" {
			targetCategories, err = readReviewCategoryTarget(ctx, m.tx, input.CategoryPath)
			if err != nil {
				return Review{}, err
			}
			if input.Action == "correct" && *input.CorrectedValue != targetCategories[0].category.Name {
				return Review{}, ErrDomainInput
			}
		}
		categorySelected := before.FieldKey == "category" && input.Action != "reject"
		categoryChanged := categorySelected && !sameParent(previousCategory, &input.CategoryPath[0].ID)
		if categorySelected {
			if err = verifyReviewCategoryHistory(ctx, m.tx, m.dataset, categories, targetCategories); err != nil {
				return Review{}, err
			}
		}
		tags, err := readReviewTagAuthority(ctx, m.tx, item.ID)
		if err != nil {
			return Review{}, err
		}
		tagSelected := before.FieldKey == "tag" && input.Action != "reject"
		var tagSelection reviewTagSelection
		var tagOtherOwners []reviewTagOwner
		if tagSelected {
			tagSelection, err = readReviewTagTarget(ctx, m.tx, m.dataset, item.ID, tags, *input.TagTarget)
			if err != nil {
				return Review{}, err
			}
			if input.Action == "correct" && *input.CorrectedValue != tagSelection.tag.Name {
				return Review{}, ErrDomainInput
			}
			tagOtherOwners, err = readReviewTagOtherOwners(ctx, m.tx, m.dataset, item.ID, tagSelection.tag.ID)
			if err != nil {
				return Review{}, err
			}
		}
		for _, target := range []struct {
			kind, id string
			revision int64
		}{{"item", item.ID, item.Revision}, {"ai_review", before.ID, before.Revision}} {
			current, present, err := readSyncBackfillCurrent(ctx, m.tx, target.kind, target.id)
			if err != nil {
				return Review{}, err
			}
			if present {
				if current.revision != target.revision {
					return Review{}, ErrDomainState
				}
				if err = validateCurrentProjectionSource(ctx, m.tx, target.kind, target.id, current.revision, []byte(current.payload)); err != nil {
					return Review{}, err
				}
			}
		}
		if counter, err := readSyncItemCounter(ctx, m.tx, m.dataset, item.ID); err != nil || !counter.Valid || counter.Int64 != item.Revision {
			if err != nil {
				return Review{}, err
			}
			return Review{}, ErrDomainState
		}
		if counter, err := readSyncReviewCounter(ctx, m.tx, m.dataset, id); err != nil || !counter.Valid || counter.Int64 != before.Revision {
			if err != nil {
				return Review{}, err
			}
			return Review{}, ErrDomainState
		}
		watermark, _, err := readSyncWatermark(ctx, m.tx, m.dataset.Floor)
		if err != nil {
			return Review{}, err
		}
		ids, err := queryIDs(ctx, m.tx, "SELECT id FROM item_units WHERE item_id=? ORDER BY id", item.ID)
		if err != nil {
			return Review{}, err
		}
		units := make([]Unit, 0, len(ids))
		type searchTarget struct {
			kind, id string
			revision int64
		}
		targets := []searchTarget{{kind: "item", id: item.ID}}
		for _, unitID := range ids {
			unit, err := loadUnit(ctx, m.tx, unitID)
			if err != nil {
				return Review{}, err
			}
			if unit.ItemID != item.ID {
				return Review{}, ErrDomainState
			}
			units = append(units, unit)
			targets = append(targets, searchTarget{kind: "unit", id: unitID})
		}
		for i := range targets {
			target := &targets[i]
			entry, err := readSyncSearchCoverageEntry(ctx, m.tx, m.dataset, target.kind, target.id)
			if err != nil {
				return Review{}, err
			}
			if entry.ItemID != item.ID || entry.ItemRevision != item.Revision {
				return Review{}, ErrDomainState
			}
			target.revision = 1
			if entry.SearchRevision != nil {
				target.revision = *entry.SearchRevision + 1
			}
		}
		var created sql.NullString
		if err = m.tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(created_at AS BLOB))<=40000 THEN created_at END
 FROM ai_review_entries WHERE id=?`, id).Scan(&created); err != nil {
			return Review{}, err
		}
		if !created.Valid || !authString(created.String, 1, 10000) {
			return Review{}, ErrDomainState
		}
		expected := before
		expected.Revision++
		instant := stamp(m.now)
		expected.ReviewedAt = &instant
		switch input.Action {
		case "accept":
			expected.State, expected.EffectiveValue = "accepted", &expected.RawValue
		case "correct":
			expected.State, expected.CorrectedValue = "corrected", input.CorrectedValue
			expected.EffectiveValue = input.CorrectedValue
		case "reject":
			expected.State, expected.EffectiveValue = "rejected", nil
		}
		if input.Action != "reject" && (before.FieldKey == "title" || before.FieldKey == "brand" || before.FieldKey == "model") {
			value := *expected.EffectiveValue
			after := item.ItemData
			var statement string
			switch before.FieldKey {
			case "title":
				after.Name, statement = value, "UPDATE items SET name=? WHERE id=?"
			case "brand":
				after.Brand, statement = &value, "UPDATE items SET brand=? WHERE id=?"
			case "model":
				after.Model, statement = &value, "UPDATE items SET model=? WHERE id=?"
			}
			if !validItemData(after, true) {
				return Review{}, ErrDomainInput
			}
			if !reflect.DeepEqual(after, item.ItemData) {
				if err = requireDomainRow(m.tx.ExecContext(ctx, statement, value, item.ID)); err != nil {
					return Review{}, err
				}
				item.ItemData = after
			}
		}
		if before.FieldKey == "category" && input.Action != "reject" {
			targetID := input.CategoryPath[0].ID
			if categoryChanged {
				if err = requireDomainRow(m.tx.ExecContext(ctx, "UPDATE items SET category_id=? WHERE id=?", targetID, item.ID)); err != nil {
					return Review{}, err
				}
				for _, categoryID := range []*string{previousCategory, &targetID} {
					if categoryID != nil {
						if err = m.touchCategoryPath(*categoryID); err != nil {
							return Review{}, err
						}
					}
				}
				item.CategoryID = &targetID
			}
			audit, err := json.Marshal(struct {
				PreviousCategoryID *string             `json:"previous_category_id"`
				Category           ReviewCategoryProof `json:"category"`
			}{previousCategory, input.CategoryPath[0]})
			if err != nil {
				return Review{}, err
			}
			m.note = string(audit)
		}
		expectedCategories, err := expectedReviewCategoryPath(m, categories, categoryChanged, instant)
		if err != nil {
			return Review{}, err
		}
		expectedTargets, err := expectedReviewCategoryPath(m, targetCategories, categoryChanged, instant)
		if err != nil {
			return Review{}, err
		}
		if categoryChanged {
			expectedIDs := make(map[string]bool, len(expectedCategories)+len(expectedTargets))
			for _, path := range [][]reviewCategoryAuthority{expectedCategories, expectedTargets} {
				for _, entry := range path {
					expectedIDs[entry.category.ID] = true
				}
			}
			for key := range m.pending {
				if key.kind == "category" && !expectedIDs[key.id] {
					return Review{}, ErrDomainState
				}
			}
		}
		expectedTags := tags
		if tagSelected {
			expectedTags, err = addReviewedTag(m, item.ID, tags, tagSelection, instant)
			if err != nil {
				return Review{}, err
			}
			audit, err := json.Marshal(struct {
				Tag                ReviewTagProof `json:"tag"`
				PreviouslyAssigned bool           `json:"previously_assigned"`
			}{*input.TagTarget, tagSelection.previouslyAssigned})
			if err != nil {
				return Review{}, err
			}
			m.note = string(audit)
		}
		if err = requireDomainRow(m.tx.ExecContext(ctx, `UPDATE ai_review_entries SET state=?,corrected_value=?,reviewed_at=?,updated_at=? WHERE id=?`,
			expected.State, expected.CorrectedValue, instant, instant, id)); err != nil {
			return Review{}, err
		}
		next, err := m.touch("ai_review", id, false)
		if err != nil {
			return Review{}, err
		}
		if next != expected.Revision {
			return Review{}, ErrDomainState
		}
		if err = m.touchItemSearch(item.ID, true); err != nil {
			return Review{}, err
		}
		item.Revision++
		itemPayload, err := json.Marshal(item.ItemData)
		if err != nil {
			return Review{}, err
		}
		reviewPayload, err := json.Marshal(syncReviewData{ID: expected.ID, ItemID: expected.ItemID, State: expected.State,
			EffectiveValue: expected.EffectiveValue, FieldKey: expected.FieldKey, MediaID: expected.MediaID})
		if err != nil {
			return Review{}, err
		}
		m.finalChecks = append(m.finalChecks, func() error {
			dataset, err := readSyncDataset(ctx, m.tx)
			if err != nil {
				return err
			}
			if dataset != m.dataset {
				return ErrDomainState
			}
			actual, err := loadReview(ctx, m.tx, id)
			if errors.Is(err, ErrNotFound) || err == nil && !reflect.DeepEqual(actual, expected) {
				return ErrDomainState
			}
			if err != nil {
				return err
			}
			var sourceCreated, sourceUpdated sql.NullString
			if err = m.tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(created_at AS BLOB))=? THEN created_at END,
 CASE WHEN length(CAST(updated_at AS BLOB))=? THEN updated_at END FROM ai_review_entries WHERE id=?`, len(created.String), len(instant), id).
				Scan(&sourceCreated, &sourceUpdated); err != nil {
				return err
			}
			if !sourceCreated.Valid || !sourceUpdated.Valid || sourceCreated.String != created.String || sourceUpdated.String != instant {
				return ErrDomainState
			}
			actualItem, err := loadItem(ctx, m.tx, item.ID)
			if errors.Is(err, ErrNotFound) || err == nil && !reflect.DeepEqual(actualItem, item) {
				return ErrDomainState
			}
			if err != nil {
				return err
			}
			var itemUpdated sql.NullString
			if err = m.tx.QueryRowContext(ctx, "SELECT CASE WHEN length(CAST(updated_at AS BLOB))=? THEN updated_at END FROM items WHERE id=?", len(instant), item.ID).Scan(&itemUpdated); err != nil {
				return err
			}
			if !itemUpdated.Valid || itemUpdated.String != instant {
				return ErrDomainState
			}
			if item.CategoryID != nil {
				if err = verifySyncTaxonomyCoverageEntry(ctx, m.tx, "category", *item.CategoryID); err != nil {
					return err
				}
			}
			paths := []struct {
				id       *string
				expected []reviewCategoryAuthority
			}{{previousCategory, expectedCategories}}
			if len(input.CategoryPath) > 0 {
				paths = append(paths, struct {
					id       *string
					expected []reviewCategoryAuthority
				}{&input.CategoryPath[0].ID, expectedTargets})
			}
			checked := make(map[string]bool)
			for _, path := range paths {
				actualCategories, err := readReviewCategoryAuthority(ctx, m.tx, path.id)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(path.expected, actualCategories) {
					return ErrDomainState
				}
				if categoryChanged {
					for _, entry := range path.expected {
						if checked[entry.category.ID] {
							continue
						}
						checked[entry.category.ID] = true
						if err = verifySyncFrozenUpsert(ctx, m.tx, "category", entry.category.ID, entry.category.Revision, watermark, entry.current.payload, instant); err != nil {
							return err
						}
					}
				}
			}
			if categorySelected {
				if err = verifyReviewCategoryHistory(ctx, m.tx, dataset, expectedCategories, expectedTargets); err != nil {
					return err
				}
			}
			actualTags, err := readReviewTagAuthority(ctx, m.tx, item.ID)
			if err != nil {
				return err
			}
			if !slices.Equal(expectedTags, actualTags) {
				return ErrDomainState
			}
			if tagSelected {
				otherOwners, err := readReviewTagOtherOwners(ctx, m.tx, m.dataset, item.ID, tagSelection.tag.ID)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(tagOtherOwners, otherOwners) {
					return ErrDomainState
				}
				var selected *reviewTagAuthority
				for i := range expectedTags {
					if expectedTags[i].tag.ID == tagSelection.tag.ID {
						selected = &expectedTags[i]
						break
					}
				}
				if selected == nil {
					return ErrDomainState
				}
				for _, target := range []struct {
					kind, identity string
					revision       int64
					payload        string
				}{
					{"tag", selected.tag.ID, selected.tag.Revision, selected.tagCurrent.payload},
					{"item_tag", tagSelection.identity, selected.membershipRevision, selected.linkCurrent.payload},
				} {
					counter, err := readSyncClassificationCounter(ctx, m.tx, dataset, target.kind, target.identity)
					if err != nil {
						return err
					}
					if !counter.Valid || counter.Int64 != target.revision {
						return ErrDomainState
					}
					if !tagSelection.previouslyAssigned {
						if err = verifySyncFrozenUpsert(ctx, m.tx, target.kind, target.identity, target.revision, watermark, target.payload, instant); err != nil {
							return err
						}
					}
				}
			}
			actualIDs, err := queryIDs(ctx, m.tx, "SELECT id FROM item_units WHERE item_id=? ORDER BY id", item.ID)
			if err != nil {
				return err
			}
			if !slices.Equal(ids, actualIDs) {
				return ErrDomainState
			}
			for _, unit := range units {
				actualUnit, err := loadUnit(ctx, m.tx, unit.ID)
				if errors.Is(err, ErrNotFound) || err == nil && !reflect.DeepEqual(actualUnit, unit) {
					return ErrDomainState
				}
				if err != nil {
					return err
				}
			}
			itemCounter, err := readSyncItemCounter(ctx, m.tx, dataset, item.ID)
			if err != nil {
				return err
			}
			reviewCounter, err := readSyncReviewCounter(ctx, m.tx, dataset, id)
			if err != nil {
				return err
			}
			if !itemCounter.Valid || itemCounter.Int64 != item.Revision || !reviewCounter.Valid || reviewCounter.Int64 != expected.Revision {
				return ErrDomainState
			}
			for _, target := range []struct {
				kind, id string
				revision int64
				payload  []byte
			}{{"item", item.ID, item.Revision, itemPayload}, {"ai_review", id, expected.Revision, reviewPayload}} {
				current, present, err := readSyncBackfillCurrent(ctx, m.tx, target.kind, target.id)
				if err != nil {
					return err
				}
				if !present || current.revision != target.revision || current.payload != string(target.payload) || current.updated != instant {
					return ErrDomainState
				}
				if err = validateCurrentProjectionSource(ctx, m.tx, target.kind, target.id, target.revision, target.payload); err != nil {
					return err
				}
				if err = verifySyncFrozenUpsert(ctx, m.tx, target.kind, target.id, target.revision, watermark, string(target.payload), instant); err != nil {
					return err
				}
			}
			for _, target := range targets {
				identity := projectionPair(target.kind, target.id)
				counter, err := readSyncSearchCounter(ctx, m.tx, dataset, identity)
				if err != nil {
					return err
				}
				pending, ok := m.pending[projectionKey{"search_doc", identity}]
				if !ok || pending.deleted || !counter.Valid || pending.revision != target.revision || counter.Int64 != target.revision {
					return ErrDomainState
				}
				if err = verifyReviewSearchCache(ctx, m.tx, target.kind, target.id, target.revision, instant); err != nil {
					return err
				}
			}
			return nil
		})
		return expected, nil
	})
}

// Compare the newly materialized cache to source after all transaction writes.
// This is not an integrity check of the FTS shadow tables or a historical proof.
func verifyReviewSearchCache(ctx context.Context, tx *sql.Tx, kind, id string, revision int64, updated string) error {
	statement := `SELECT CASE WHEN length(CAST(title AS BLOB))=? THEN title END,
 CASE WHEN length(CAST(identifiers AS BLOB))=? THEN identifiers END,
 CASE WHEN length(CAST(details AS BLOB))=? THEN details END,
 CASE WHEN length(CAST(reviewed_ai AS BLOB))=? THEN reviewed_ai END,revision,
 CASE WHEN length(CAST(updated_at AS BLOB))=? THEN updated_at END FROM `
	if kind == "item" {
		statement += "search_documents WHERE item_id=?"
	} else if kind == "unit" {
		statement += "unit_search_documents WHERE unit_id=?"
	} else {
		return ErrDomainState
	}
	expected, err := readSearchProjectionText(ctx, tx, kind, id)
	if err != nil {
		return err
	}
	var title, identifiers, details, reviewed, actualUpdated sql.NullString
	var actualRevision int64
	err = tx.QueryRowContext(ctx, statement, len(expected.title), len(expected.identifiers), len(expected.details), len(expected.reviewed), len(updated), id).
		Scan(&title, &identifiers, &details, &reviewed, &actualRevision, &actualUpdated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDomainState
	}
	if err != nil {
		return err
	}
	if !title.Valid || !identifiers.Valid || !details.Valid || !reviewed.Valid || !actualUpdated.Valid ||
		(searchText{title.String, identifiers.String, details.String, reviewed.String}) != expected || actualRevision != revision || actualUpdated.String != updated {
		return ErrDomainState
	}
	return nil
}

// The candidate counter must not trail retained changes or same-dataset
// snapshots. As with other counters, a truthful retention floor is required.
func readSyncReviewCounter(ctx context.Context, tx *sql.Tx, dataset syncDataset, id string) (sql.NullInt64, error) {
	if _, _, err := readSyncWatermark(ctx, tx, dataset.Floor); err != nil {
		return sql.NullInt64{}, err
	}
	var counter, historical, frozen sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT
 (SELECT revision FROM projection_revisions WHERE entity_type='ai_review' AND entity_id=?),
 (SELECT MAX(entity_revision) FROM sync_changes WHERE entity_type='ai_review' AND entity_id=?),
 (SELECT MAX(r.entity_revision) FROM sync_snapshot_rows r JOIN sync_snapshots s ON s.id=r.snapshot_id
  WHERE r.entity_type='ai_review' AND r.entity_id=? AND s.server_instance_id=? AND s.dataset_epoch=? AND s.projection_version=?)`,
		id, id, id, dataset.Instance, dataset.Epoch, dataset.Version).Scan(&counter, &historical, &frozen)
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

func (value Review) validateDomainResult() error {
	if !validDomainID(value.ID) || !validDomainID(value.ItemID) || value.Revision < 1 || value.Revision > maxSafeInteger ||
		!authString(value.FieldKey, 1, 100) || !authString(value.RawValue, 0, 10000) ||
		value.CorrectedValue != nil && !authString(*value.CorrectedValue, 0, 10000) ||
		value.MediaID != nil && !validDomainID(*value.MediaID) || value.SourceJobID != nil && !validDomainID(*value.SourceJobID) ||
		value.ModelID != nil && !validDomainID(*value.ModelID) || value.ReviewedAt != nil && !validPurchaseInstant(*value.ReviewedAt) ||
		value.Confidence != nil && (math.IsNaN(*value.Confidence) || math.IsInf(*value.Confidence, 0) || *value.Confidence < 0 || *value.Confidence > 1) {
		return ErrDomainState
	}
	switch value.State {
	case "needs_review":
		if value.EffectiveValue != nil {
			return ErrDomainState
		}
	case "rejected":
		if value.ReviewedAt == nil || value.EffectiveValue != nil {
			return ErrDomainState
		}
	case "accepted":
		if value.ReviewedAt == nil || value.EffectiveValue == nil || *value.EffectiveValue != value.RawValue {
			return ErrDomainState
		}
	case "corrected":
		if value.ReviewedAt == nil || value.CorrectedValue == nil || value.EffectiveValue == nil || *value.EffectiveValue != *value.CorrectedValue {
			return ErrDomainState
		}
	default:
		return ErrDomainState
	}
	return nil
}
