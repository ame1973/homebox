package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

// Review is private review source, not an offline projection or proof of model provenance.
type Review struct {
	ID             string   `json:"id"`
	Revision       int64    `json:"revision"`
	ItemID         string   `json:"item_id"`
	FieldKey       string   `json:"field_key"`
	RawValue       string   `json:"raw_value"`
	CorrectedValue *string  `json:"corrected_value"`
	State          string   `json:"state"`
	MediaID        *string  `json:"media_id"`
	SourceJobID    *string  `json:"source_job_id"`
	EffectiveValue *string  `json:"effective_value"`
	Confidence     *float64 `json:"confidence"`
	ModelID        *string  `json:"model_id"`
	ReviewedAt     *string  `json:"reviewed_at"`
}

type ReviewFilters struct {
	State  string `json:"state"`
	ItemID string `json:"item_id"`
}

type ReviewList = metadataList[Review]

type Reviews struct{ auth *Auth }

func NewReviews(auth *Auth) (*Reviews, error) {
	if auth == nil || auth.store == nil || auth.store.db == nil {
		return nil, ErrDomainInput
	}
	return &Reviews{auth: auth}, nil
}

// Page returns a live, principal-scoped view of the retained review sources.
// It does not publish OCR, validate image bytes, or certify worker provenance.
func (reviews *Reviews) Page(ctx context.Context, token, cursor string, limit int, filters ReviewFilters) (ReviewList, error) {
	if ctx == nil || reviews == nil || reviews.auth == nil || reviews.auth.store == nil || reviews.auth.store.db == nil ||
		filters.ItemID != "" && !validDomainID(filters.ItemID) || !validReviewFilterState(filters.State) {
		return ReviewList{}, ErrDomainInput
	}
	scope, err := json.Marshal(filters)
	if err != nil {
		return ReviewList{}, err
	}
	purpose := "ai-review-list-cursor-v1:" + authDigest(string(scope))
	return readMetadataPage(ctx, reviews.auth, token, cursor, limit, purpose,
		func(ctx context.Context, tx *sql.Tx, after string, size int) (metadataPage[Review], error) {
			return listReviews(ctx, tx, after, size, filters)
		})
}

func validReviewFilterState(value string) bool {
	switch value {
	case "", "needs_review", "accepted", "corrected", "rejected":
		return true
	default:
		return false
	}
}

func listReviews(ctx context.Context, tx *sql.Tx, after string, limit int, filters ReviewFilters) (metadataPage[Review], error) {
	statement := "SELECT CASE WHEN length(CAST(id AS BLOB))<=512 THEN id END FROM ai_review_entries"
	var clauses []string
	var args []any
	if after != "" {
		clauses = append(clauses, "id>?")
		args = append(args, after)
	}
	if filters.State != "" {
		clauses = append(clauses, "state=?")
		args = append(args, filters.State)
	}
	if filters.ItemID != "" {
		clauses = append(clauses, "item_id=?")
		args = append(args, filters.ItemID)
	}
	if len(clauses) > 0 {
		statement += " WHERE " + strings.Join(clauses, " AND ")
	}
	statement += " ORDER BY id LIMIT ?"
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return metadataPage[Review]{}, err
	}
	ids := make([]string, 0, limit+1)
	readErr := func() error {
		previous := after
		for rows.Next() {
			var id sql.NullString
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if !id.Valid || !validDomainID(id.String) || id.String <= previous {
				return ErrDomainState
			}
			ids = append(ids, id.String)
			previous = id.String
		}
		return nil
	}()
	if err = errors.Join(readErr, rows.Err(), rows.Close()); err != nil {
		return metadataPage[Review]{}, err
	}
	page := metadataPage[Review]{Data: make([]Review, 0, limit)}
	for _, id := range ids {
		value, err := loadReview(ctx, tx, id)
		if err != nil {
			return metadataPage[Review]{}, err
		}
		page.Data = append(page.Data, value)
	}
	if len(page.Data) > limit {
		page.NextID = page.Data[limit-1].ID
		page.Data = page.Data[:limit]
	}
	return page, nil
}

func loadReview(ctx context.Context, tx *sql.Tx, id string) (Review, error) {
	source, err := loadSyncReviewSource(ctx, tx, id)
	if err != nil {
		return Review{}, err
	}
	var raw, corrected, job, model, reviewed sql.NullString
	var correctedNull, jobNull, modelNull, reviewedNull bool
	var confidence sql.NullFloat64
	err = tx.QueryRowContext(ctx, `SELECT
 CASE WHEN length(CAST(raw_value AS BLOB))<=40000 THEN raw_value END,
 CASE WHEN length(CAST(corrected_value AS BLOB))<=40000 THEN corrected_value END,corrected_value IS NULL,
 CASE WHEN length(CAST(source_job_id AS BLOB))<=512 THEN source_job_id END,source_job_id IS NULL,
 CASE WHEN length(CAST(model_id AS BLOB))<=512 THEN model_id END,model_id IS NULL,
 CASE WHEN length(CAST(reviewed_at AS BLOB))<=35 THEN reviewed_at END,reviewed_at IS NULL,confidence
 FROM ai_review_entries WHERE id=?`, id).
		Scan(&raw, &corrected, &correctedNull, &job, &jobNull, &model, &modelNull, &reviewed, &reviewedNull, &confidence)
	if errors.Is(err, sql.ErrNoRows) {
		return Review{}, ErrDomainState
	}
	if err != nil {
		return Review{}, err
	}
	if !raw.Valid || !authString(raw.String, 0, 10000) ||
		!correctedNull && (!corrected.Valid || !authString(corrected.String, 0, 10000)) ||
		!jobNull && (!job.Valid || !validDomainID(job.String)) ||
		!modelNull && (!model.Valid || !validDomainID(model.String)) ||
		!reviewedNull && (!reviewed.Valid || !validPurchaseInstant(reviewed.String)) ||
		confidence.Valid && (math.IsNaN(confidence.Float64) || math.IsInf(confidence.Float64, 0) || confidence.Float64 < 0 || confidence.Float64 > 1) {
		return Review{}, ErrDomainState
	}
	if !jobNull {
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ai_jobs WHERE id=?)", job.String).Scan(&exists); err != nil {
			return Review{}, err
		}
		if !exists {
			return Review{}, ErrDomainState
		}
	}
	value := Review{ID: source.Data.ID, Revision: source.Revision, ItemID: source.Data.ItemID,
		FieldKey: source.Data.FieldKey, RawValue: raw.String, State: source.Data.State,
		MediaID: source.Data.MediaID, EffectiveValue: source.Data.EffectiveValue}
	if !correctedNull {
		value.CorrectedValue = &corrected.String
	}
	if !jobNull {
		value.SourceJobID = &job.String
	}
	if !modelNull {
		value.ModelID = &model.String
	}
	if !reviewedNull {
		value.ReviewedAt = &reviewed.String
	}
	if confidence.Valid {
		value.Confidence = &confidence.Float64
	}
	return value, nil
}
