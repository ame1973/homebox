//go:build linux

package store

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"time"
)

const maxAccessDrillDatabase = 64 << 20

// Only called after complete canonical verification. Read the first member
// again from the same anonymous plaintext, never a caller-selected DB path.
func resetArchiveCopy(ctx context.Context, reader *tar.Reader, inventory RecoveryInventory, persist func([]byte) error) (finalErr error) {
	header, err := reader.Next()
	if err != nil || header.Name != "db/homebox.sqlite" || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxAccessDrillDatabase {
		return errInvalidArchive
	}
	data := make([]byte, header.Size)
	defer clear(data)
	if _, err = io.ReadFull(reader, data); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, db.Close()) }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { finalErr = errors.Join(finalErr, conn.Close()) }()
	err = conn.Raw(func(raw any) error {
		// The pinned driver copies into SQLite-owned, resizable memory.
		memory, ok := raw.(interface{ Deserialize([]byte) error })
		if !ok {
			return ErrDomainState
		}
		return memory.Deserialize(data)
	})
	if err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA temp_store=MEMORY; PRAGMA foreign_keys=ON; PRAGMA recursive_triggers=ON"); err != nil {
		return err
	}
	if err = resetDrillAccess(ctx, conn, inventory); err != nil || persist == nil {
		return err
	}
	var snapshot []byte
	err = conn.Raw(func(raw any) error {
		memory, ok := raw.(interface{ Serialize() ([]byte, error) })
		if !ok {
			return ErrDomainState
		}
		var serializeErr error
		snapshot, serializeErr = memory.Serialize()
		return serializeErr
	})
	defer clear(snapshot)
	if err != nil || len(snapshot) == 0 || len(snapshot) > maxAccessDrillDatabase {
		return errors.Join(ErrDomainState, err)
	}
	return persist(snapshot)
}

// This transaction is for disposable recovery drills only. Retain the server
// identity, historical events and receipts; never reissue an old capability.
func resetDrillAccess(ctx context.Context, conn *sql.Conn, inventory RecoveryInventory) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	dataset, err := readSyncDataset(ctx, tx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	epoch := rand.Text()
	if epoch == dataset.Epoch {
		return ErrDomainState
	}
	if err = requireDomainRow(tx.ExecContext(ctx, `UPDATE sync_state SET dataset_epoch=?,updated_at=? WHERE singleton=1 AND dataset_epoch=?`, epoch, stamp(now), dataset.Epoch)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE sessions SET revoked_at=? WHERE revoked_at IS NULL`, stamp(now)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM auth_bootstrap; DELETE FROM auth_reauth_grants`); err != nil {
		return err
	}
	audit, err := appendAuthAudit(ctx, tx, "recovery_access_drill", nil, now)
	if err != nil {
		return err
	}
	var safe bool
	err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM sessions WHERE revoked_at IS NULL OR dataset_epoch=?)
 AND NOT EXISTS(SELECT 1 FROM auth_bootstrap) AND NOT EXISTS(SELECT 1 FROM auth_reauth_grants)
 AND EXISTS(SELECT 1 FROM security_audit WHERE id=? AND event_type='recovery_access_drill' AND admin_id IS NULL AND occurred_at=? AND details_json='{}')`, epoch, audit, stamp(now)).Scan(&safe)
	if err != nil || !safe {
		return errors.Join(err, ErrDomainState)
	}
	dataset.Epoch = epoch
	if current, err := readSyncDataset(ctx, tx); err != nil || current != dataset {
		return errors.Join(err, ErrDomainState)
	}
	if current, err := checkRecoveryInventory(ctx, tx); err != nil || current != inventory {
		return errors.Join(err, ErrDomainState)
	}
	if err = integrity(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
