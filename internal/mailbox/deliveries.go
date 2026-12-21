package mailbox

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/kelos-dev/agora"
)

func (s *Store) Inbox(ctx context.Context, actor string, after int64, limit int) ([]agora.Delivery, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+messageColumns+`,d.id,d.expiry_ms
        FROM deliveries d JOIN messages m ON m.seq=d.seq
        WHERE d.recipient=? AND d.ack_ms IS NULL AND d.seq>? ORDER BY d.seq LIMIT ?`, actor, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agora.Delivery{}
	now := time.Now().UnixMilli()
	for rows.Next() {
		var d agora.Delivery
		var ms int64
		if err := scanMessage(rows, &d.Message, &d.ID, &ms); err != nil {
			return nil, err
		}
		if ms > now {
			t := time.UnixMilli(ms).UTC()
			d.LeaseExpiresAt = &t
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Receive returns nil on timeout. Subscribe before checking SQLite so a send
// between the check and the wait always wakes this receiver.
func (s *Store) Receive(ctx context.Context, actor, token string, req agora.ReceiveRequest) (*agora.Lease, error) {
	if req.WaitSeconds < 0 || req.WaitSeconds > 30 {
		return nil, ErrInvalid
	}
	deadline := time.Now().Add(time.Duration(req.WaitSeconds) * time.Second)
	for {
		s.mu.Lock()
		changed := s.changed
		s.mu.Unlock()
		lease, next, err := s.claim(ctx, actor, token, req.DeliveryID)
		if err != nil || lease != nil || !time.Now().Before(deadline) {
			return lease, err
		}
		delay := time.Until(deadline)
		if !next.IsZero() {
			delay = min(delay, time.Until(next))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		case <-time.After(delay):
		}
	}
}

func (s *Store) claim(ctx context.Context, actor, token, id string) (*agora.Lease, time.Time, error) {
	var next time.Time
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, next, err
	}
	defer tx.Rollback()
	// A credential may have been revoked while this request was waiting.
	var active bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identities WHERE handle=? AND token_hash=?)", actor, digest(token)).Scan(&active); err != nil {
		return nil, next, err
	}
	if !active {
		return nil, next, ErrUnauthorized
	}

	now := time.Now()
	const eligible = `recipient=? AND ack_ms IS NULL AND (?='' OR id=?)`
	var d agora.Lease
	var seq int64
	err = tx.QueryRowContext(ctx, `SELECT id,seq FROM deliveries WHERE `+eligible+` AND expiry_ms<=? ORDER BY seq LIMIT 1`, actor, id, id, now.UnixMilli()).Scan(&d.ID, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		var ms sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT min(expiry_ms) FROM deliveries WHERE "+eligible, actor, id, id).Scan(&ms); err != nil {
			return nil, next, err
		}
		if ms.Valid {
			next = time.UnixMilli(ms.Int64)
		}
		return nil, next, nil
	}
	if err != nil {
		return nil, next, err
	}
	expires := now.Add(time.Minute).UTC().Truncate(time.Millisecond)
	d.LeaseExpiresAt = &expires
	d.Token = rand.Text()
	if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET lease_hash=?,expiry_ms=?,attempts=attempts+1 WHERE id=?", digest(d.Token), expires.UnixMilli(), d.ID); err != nil {
		return nil, next, err
	}
	row := tx.QueryRowContext(ctx, "SELECT "+messageColumns+`,coalesce(i.description,'')
        FROM messages m LEFT JOIN identities i ON i.handle=m.sender AND i.token_hash IS NOT NULL
        WHERE m.seq=?`, seq)
	if err := scanMessage(row, &d.Message, &d.SenderDescription); err != nil {
		return nil, next, err
	}
	if err := tx.Commit(); err != nil {
		return nil, next, err
	}
	return &d, next, nil
}

func (s *Store) Ack(ctx context.Context, actor, id, token string) error {
	if token == "" {
		return ErrInvalid
	}
	// Retain the winning token digest so an acknowledgement can be retried
	// even after its original deadline, without accepting stale attempts.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	res, err := tx.ExecContext(ctx, `UPDATE deliveries SET ack_ms=coalesce(ack_ms,?)
        WHERE id=? AND recipient=? AND lease_hash=? AND (ack_ms IS NOT NULL OR expiry_ms>?)`, now, id, actor, digest(token), now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrLease
	}
	return tx.Commit()
}
