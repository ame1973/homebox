package store

import (
	"context"
	"database/sql"
	"errors"

	"homebox/internal/embedding"
)

// AIModelSource contains retained registry claims, not a verified artifact,
// complete manifest, mutation proof, or guarantee that a model is usable.
type AIModelSource struct {
	ModelKey          string `json:"model_key"`
	ModelID           string `json:"model_id"`
	ModelRevision     string `json:"model_revision"`
	PreprocessVersion string `json:"preprocess_version"`
	Dimension         int64  `json:"dimension"`
	SHA256            string `json:"sha256"`
	Active            bool   `json:"active"`
}

const maxAIModelSources = 500

const aiModelSourceSelect = `SELECT
 CASE WHEN length(CAST(model_key AS BLOB))<=1024 THEN model_key END,
 CASE WHEN length(CAST(model_id AS BLOB))<=512 THEN model_id END,
 CASE WHEN length(CAST(revision AS BLOB))<=512 THEN revision END,
 CASE WHEN length(CAST(preprocess_version AS BLOB))<=512 THEN preprocess_version END,
 dimension,CASE WHEN length(CAST(sha256 AS BLOB))<=64 THEN sha256 END,active
 FROM ai_model_registry`

func scanAIModelSource(row rowScanner) (AIModelSource, error) {
	var value AIModelSource
	var key, id, revision, preprocessing, digest sql.NullString
	var active int64
	if err := row.Scan(&key, &id, &revision, &preprocessing, &value.Dimension, &digest, &active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AIModelSource{}, ErrNotFound
		}
		return AIModelSource{}, err
	}
	if !key.Valid || !authString(key.String, 1, 256) || !id.Valid || !validDomainID(id.String) ||
		!revision.Valid || !authString(revision.String, 1, 128) ||
		!preprocessing.Valid || !authString(preprocessing.String, 1, 128) ||
		value.Dimension < 1 || value.Dimension > embedding.MaxDimension || !digest.Valid || !validMediaDigest(digest.String) ||
		(active != 0 && active != 1) {
		return AIModelSource{}, ErrDomainState
	}
	value.ModelKey, value.ModelID, value.ModelRevision, value.PreprocessVersion = key.String, id.String, revision.String, preprocessing.String
	value.SHA256, value.Active = digest.String, active == 1
	return value, nil
}

func loadAIModelSource(ctx context.Context, query queryer, key string) (AIModelSource, error) {
	value, err := scanAIModelSource(query.QueryRowContext(ctx, aiModelSourceSelect+" WHERE model_key=?", key))
	if err == nil && value.ModelKey != key {
		return AIModelSource{}, ErrDomainState
	}
	return value, err
}

// ReadAIModelSource reads one exact registry row after completed-session activity.
// A later command must revalidate source and verify actual model artifacts in its
// own transaction; this diagnostic does not pin an active model or its bytes.
func (a *Auth) ReadAIModelSource(ctx context.Context, token, key string) (AIModelSource, error) {
	if !authString(key, 1, 256) {
		return AIModelSource{}, ErrDomainInput
	}
	return readAIModelSources(ctx, a, token, func(tx *sql.Tx) (AIModelSource, error) {
		return loadAIModelSource(ctx, tx, key)
	})
}

// ReadAIModelSources returns the complete bounded live registry, not a manifest
// or coverage certificate. More than 500 rows or any invalid row withholds all.
func (a *Auth) ReadAIModelSources(ctx context.Context, token string) ([]AIModelSource, error) {
	return readAIModelSources(ctx, a, token, func(tx *sql.Tx) ([]AIModelSource, error) {
		rows, err := tx.QueryContext(ctx, aiModelSourceSelect+" ORDER BY model_key LIMIT ?", maxAIModelSources+1)
		if err != nil {
			return nil, err
		}
		values := make([]AIModelSource, 0)
		readErr := func() error {
			for rows.Next() {
				value, err := scanAIModelSource(rows)
				if err != nil {
					return err
				}
				if len(values) == maxAIModelSources || len(values) > 0 && values[len(values)-1].ModelKey >= value.ModelKey {
					return ErrDomainState
				}
				values = append(values, value)
			}
			return nil
		}()
		if err = errors.Join(readErr, rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		return values, nil
	})
}

// Read after the session-activity write, then recheck the same session before
// COMMIT so triggers cannot return source preceding their own write.
func readAIModelSources[T any](ctx context.Context, a *Auth, token string, read func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	if ctx == nil || a == nil || a.store == nil || a.store.db == nil {
		return zero, ErrDomainInput
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	session, err := a.loadSession(ctx, tx, token, a.now().UTC())
	if err != nil {
		return zero, err
	}
	if err = requireCompleteSession(session); err != nil {
		return zero, err
	}
	if err = finishDomainSession(ctx, a, tx, token, session); err != nil {
		return zero, err
	}
	value, err := read(tx)
	if err != nil {
		return zero, err
	}
	if _, err = checkDomainSession(ctx, a, tx, token, session, a.now().UTC()); err != nil {
		return zero, err
	}
	if err = tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}
