package mailbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"

	"github.com/kelos-dev/agora"
)

var ErrSessionConflict = errors.New("conflicting or retired Kelos Session mailbox")

// ProvisionSession binds a fresh mailbox or returns an exact retry. Sharing
// the registration handle scheme keeps retired credentials reserved too.
func (s *Store) ProvisionSession(ctx context.Context, session agora.KelosSession, hash [sha256.Size]byte) (string, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	handle := agentHandle(hash)
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT handle FROM kelos_sessions JOIN identities USING(handle)
		WHERE uid=? AND namespace=? AND name=? AND token_hash=?`,
		session.UID, session.Namespace, session.Name, hash[:]).Scan(&existing)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}

	err = tx.QueryRowContext(ctx, `INSERT INTO identities(handle,kind,description,token_hash)
		VALUES (?, 'agent', '', ?) ON CONFLICT DO NOTHING RETURNING handle`, handle, hash[:]).Scan(&handle)
	if err == nil {
		err = tx.QueryRowContext(ctx, `INSERT INTO kelos_sessions(uid,handle,namespace,name)
			VALUES (?,?,?,?) ON CONFLICT DO NOTHING RETURNING handle`,
			session.UID, handle, session.Namespace, session.Name).Scan(&handle)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrSessionConflict
	}
	if err != nil {
		return "", false, err
	}
	return handle, true, tx.Commit()
}

// RetireSession also records unknown UIDs because DELETE may race the first PUT.
func (s *Store) RetireSession(ctx context.Context, uid string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE identities SET token_hash=NULL
		WHERE handle=(SELECT handle FROM kelos_sessions WHERE uid=?)`, uid); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO kelos_sessions(uid) VALUES (?)
		ON CONFLICT(uid) DO UPDATE SET namespace=NULL,name=NULL`, uid); err != nil {
		return err
	}
	return tx.Commit()
}
