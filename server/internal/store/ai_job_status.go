package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// AIJobStatus is a live diagnostic, not a job mutation proof or evidence that a
// worker, model or source image actually produced the retained claims. An error
// message may be present even for a job that is no longer failing.
type AIJobStatus struct {
	ID              string  `json:"id"`
	Kind            string  `json:"kind"`
	Status          string  `json:"status"`
	ItemID          *string `json:"item_id"`
	MediaID         *string `json:"media_id"`
	ModelID         *string `json:"model_id"`
	ModelRevision   *string `json:"model_revision"`
	ContentSHA256   *string `json:"content_sha256"`
	Attempts        int64   `json:"attempts"`
	Priority        int64   `json:"priority"`
	AvailableAt     string  `json:"available_at"`
	LeaseExpiresAt  *string `json:"lease_expires_at"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
	HasErrorMessage bool    `json:"has_error_message"`
}

type AIJobStatusPage = metadataList[AIJobStatus]

func validAIJobStatus(value string) bool {
	switch value {
	case "pending", "leased", "retry_wait", "completed", "failed", "cancelled":
		return true
	default:
		return false
	}
}

func validAIJobKind(value string) bool {
	switch value {
	case "ocr", "embedding", "classification", "rebuild":
		return true
	default:
		return false
	}
}

// PageAIJobStatus reads actual job rows after session activity. The continuation
// is live and signed, not encrypted, a snapshot, or permission to mutate a job.
func (a *Auth) PageAIJobStatus(ctx context.Context, token, cursor string, limit int, status string) (AIJobStatusPage, error) {
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil || limit < 1 || limit > 100 ||
		len(cursor) > 2048 || status != "" && !validAIJobStatus(status) {
		return AIJobStatusPage{}, ErrDomainInput
	}
	if err := ctx.Err(); err != nil {
		return AIJobStatusPage{}, err
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return AIJobStatusPage{}, err
	}
	defer tx.Rollback()
	session, err := a.loadSession(ctx, tx, token, a.now().UTC())
	if err != nil {
		return AIJobStatusPage{}, err
	}
	if err = requireCompleteSession(session); err != nil {
		return AIJobStatusPage{}, err
	}
	if err = finishDomainSession(ctx, a, tx, token, session); err != nil {
		return AIJobStatusPage{}, err
	}
	page, err := readMetadataPageTx(ctx, tx, a, token, cursor, limit, "ai-job-status-cursor-v1:"+status,
		func(ctx context.Context, tx *sql.Tx, after string, size int) (metadataPage[AIJobStatus], error) {
			return listAIJobStatus(ctx, tx, after, size, status)
		})
	if err != nil {
		return AIJobStatusPage{}, err
	}
	if _, err = checkDomainSession(ctx, a, tx, token, session, a.now().UTC()); err != nil {
		return AIJobStatusPage{}, err
	}
	if err = tx.Commit(); err != nil {
		return AIJobStatusPage{}, err
	}
	return page, nil
}

func listAIJobStatus(ctx context.Context, tx *sql.Tx, after string, limit int, status string) (metadataPage[AIJobStatus], error) {
	statement := "SELECT CASE WHEN length(CAST(id AS BLOB))<=512 THEN id END FROM ai_jobs"
	var clauses []string
	var args []any
	if after != "" {
		clauses = append(clauses, "id>?")
		args = append(args, after)
	}
	if status != "" {
		clauses = append(clauses, "status=?")
		args = append(args, status)
	}
	if len(clauses) > 0 {
		statement += " WHERE " + strings.Join(clauses, " AND ")
	}
	statement += " ORDER BY id LIMIT ?"
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return metadataPage[AIJobStatus]{}, err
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
		return metadataPage[AIJobStatus]{}, err
	}
	page := metadataPage[AIJobStatus]{Data: make([]AIJobStatus, 0, limit)}
	for _, id := range ids {
		value, err := loadAIJobStatus(ctx, tx, id)
		if err != nil {
			return metadataPage[AIJobStatus]{}, err
		}
		page.Data = append(page.Data, value)
	}
	if len(page.Data) > limit {
		page.NextID = page.Data[limit-1].ID
		page.Data = page.Data[:limit]
	}
	return page, nil
}

func loadAIJobStatus(ctx context.Context, tx *sql.Tx, id string) (AIJobStatus, error) {
	var value AIJobStatus
	var kind, status, item, media, model, modelRevision, digest, available, lease, created, updated sql.NullString
	var itemNull, mediaNull, modelNull, modelRevisionNull, digestNull, leaseNull bool
	err := tx.QueryRowContext(ctx, `SELECT id,
 CASE WHEN length(CAST(kind AS BLOB))<=64 THEN kind END,
 CASE WHEN length(CAST(status AS BLOB))<=64 THEN status END,
 CASE WHEN length(CAST(item_id AS BLOB))<=512 THEN item_id END,item_id IS NULL,
 CASE WHEN length(CAST(media_id AS BLOB))<=512 THEN media_id END,media_id IS NULL,
 CASE WHEN length(CAST(model_id AS BLOB))<=512 THEN model_id END,model_id IS NULL,
 CASE WHEN length(CAST(model_revision AS BLOB))<=512 THEN model_revision END,model_revision IS NULL,
 CASE WHEN length(CAST(content_sha256 AS BLOB))<=64 THEN content_sha256 END,content_sha256 IS NULL,
 attempts,priority,
 CASE WHEN length(CAST(available_at AS BLOB))<=35 THEN available_at END,
 CASE WHEN length(CAST(lease_expires_at AS BLOB))<=35 THEN lease_expires_at END,lease_expires_at IS NULL,
 CASE WHEN length(CAST(created_at AS BLOB))<=35 THEN created_at END,
 CASE WHEN length(CAST(updated_at AS BLOB))<=35 THEN updated_at END,error_message IS NOT NULL
 FROM ai_jobs WHERE id=?`, id).Scan(&value.ID, &kind, &status, &item, &itemNull, &media, &mediaNull,
		&model, &modelNull, &modelRevision, &modelRevisionNull, &digest, &digestNull, &value.Attempts, &value.Priority,
		&available, &lease, &leaseNull, &created, &updated, &value.HasErrorMessage)
	if errors.Is(err, sql.ErrNoRows) {
		return AIJobStatus{}, ErrDomainState
	}
	if err != nil {
		return AIJobStatus{}, err
	}
	if value.ID != id || !validDomainID(value.ID) || !kind.Valid || !validAIJobKind(kind.String) ||
		!status.Valid || !validAIJobStatus(status.String) || itemNull && mediaNull ||
		!itemNull && (!item.Valid || !validDomainID(item.String)) ||
		!mediaNull && (!media.Valid || !validDomainID(media.String)) ||
		!modelNull && (!model.Valid || !validDomainID(model.String)) ||
		!modelRevisionNull && (!modelRevision.Valid || !authString(modelRevision.String, 1, 128)) ||
		!digestNull && (!digest.Valid || !validMediaDigest(digest.String)) ||
		value.Attempts < 0 || value.Attempts > maxSafeInteger || value.Priority < -maxSafeInteger || value.Priority > maxSafeInteger ||
		!available.Valid || !validPurchaseInstant(available.String) ||
		!leaseNull && (!lease.Valid || !validPurchaseInstant(lease.String)) ||
		!created.Valid || !validPurchaseInstant(created.String) || !updated.Valid || !validPurchaseInstant(updated.String) {
		return AIJobStatus{}, ErrDomainState
	}
	value.Kind, value.Status = kind.String, status.String
	value.AvailableAt, value.CreatedAt, value.UpdatedAt = available.String, created.String, updated.String
	if !itemNull {
		value.ItemID = &item.String
		if _, err = loadItem(ctx, tx, item.String); err != nil {
			return AIJobStatus{}, mediaAuthorityError(err)
		}
	}
	if !mediaNull {
		value.MediaID = &media.String
		if _, err = loadMedia(ctx, tx, media.String); err != nil {
			return AIJobStatus{}, mediaAuthorityError(err)
		}
	}
	if !modelNull {
		value.ModelID = &model.String
	}
	if !modelRevisionNull {
		value.ModelRevision = &modelRevision.String
	}
	if !digestNull {
		value.ContentSHA256 = &digest.String
	}
	if !leaseNull {
		value.LeaseExpiresAt = &lease.String
	}
	return value, nil
}
