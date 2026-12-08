package store

import (
	"context"
	"database/sql"
	"errors"
)

// PageDigestClaims discovers actual Media metadata whose retained SHA-256 claim
// exactly equals digest. It does not inspect files, establish ownership, certify
// completeness across live pages, or authorize a later image-search result.
func (library *MediaLibrary) PageDigestClaims(ctx context.Context, token, digest, cursor string, limit int) (MediaList, error) {
	if library == nil || library.auth == nil || !validMediaDigest(digest) || limit < 1 || limit > 100 || len(cursor) > 2048 {
		return MediaList{}, ErrDomainInput
	}
	purpose := "media-digest-claims-cursor-v1\x00" + digest
	return readDomainAfterActivity(ctx, library.auth, token, func(tx *sql.Tx) (MediaList, error) {
		return readMetadataPageTx(ctx, tx, library.auth, token, cursor, limit, purpose,
			func(ctx context.Context, tx *sql.Tx, after string, size int) (metadataPage[Media], error) {
				return listMediaDigestClaims(ctx, tx, digest, after, size)
			})
	})
}

func listMediaDigestClaims(ctx context.Context, tx *sql.Tx, digest, after string, limit int) (metadataPage[Media], error) {
	statement := `SELECT CASE WHEN length(CAST(id AS BLOB))<=512 THEN id END
 FROM media WHERE sha256 COLLATE BINARY=?`
	args := []any{digest}
	if after != "" {
		statement += ` AND id COLLATE BINARY>?`
		args = append(args, after)
	}
	statement += ` ORDER BY id COLLATE BINARY LIMIT ?`
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, statement, args...)
	if err != nil {
		return metadataPage[Media]{}, err
	}
	ids := make([]string, 0, limit+1)
	readErr := func() error {
		for rows.Next() {
			var id sql.NullString
			if err := rows.Scan(&id); err != nil {
				return err
			}
			if !id.Valid || !validDomainID(id.String) || after != "" && id.String <= after || len(ids) > 0 && id.String <= ids[len(ids)-1] {
				return ErrDomainState
			}
			ids = append(ids, id.String)
		}
		return nil
	}()
	if err = errors.Join(readErr, rows.Err(), rows.Close()); err != nil {
		return metadataPage[Media]{}, err
	}
	page := metadataPage[Media]{Data: make([]Media, 0, len(ids))}
	for _, id := range ids {
		value, err := loadMedia(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			return metadataPage[Media]{}, ErrDomainState
		}
		if err != nil {
			return metadataPage[Media]{}, err
		}
		if value.ID != id || value.SHA256 != digest {
			return metadataPage[Media]{}, ErrDomainState
		}
		page.Data = append(page.Data, publicMedia(value))
	}
	if len(page.Data) > limit {
		page.Data = page.Data[:limit]
		page.NextID = page.Data[limit-1].ID
	}
	return page, nil
}
