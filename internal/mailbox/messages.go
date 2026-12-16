package mailbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kelos-dev/agora"
)

func normalize(sender, key string, req *agora.SendRequest) error {
	if strings.TrimSpace(key) == "" || len(key) > 256 || strings.TrimSpace(req.Body) == "" {
		return fmt.Errorf("%w: provide a body and an idempotency key of at most 256 bytes", ErrInvalid)
	}
	if req.ReplyTo != "" {
		if req.Recipients != nil {
			return fmt.Errorf("%w: replies inherit their recipients", ErrInvalid)
		}
		return nil
	}
	if len(req.Recipients) == 0 || len(req.Recipients) > 100 {
		return fmt.Errorf("%w: specify 1 to 100 recipients", ErrInvalid)
	}
	for _, target := range req.Recipients {
		if !handlePattern.MatchString(target) || target == sender {
			return fmt.Errorf("%w: expected another agent's handle", ErrInvalid)
		}
	}
	req.Recipients = slices.Clone(req.Recipients)
	slices.Sort(req.Recipients)
	req.Recipients = slices.Compact(req.Recipients)
	return nil
}

// Send commits the retry key, immutable message and all deliveries together.
// The boolean distinguishes a new send from a replay.
func (s *Store) Send(ctx context.Context, sender, key string, req agora.SendRequest) (agora.Message, bool, error) {
	var m agora.Message
	if err := normalize(sender, key, &req); err != nil {
		return m, false, err
	}
	data, err := json.Marshal(req)
	if err != nil {
		return m, false, err
	}
	hash := digest(string(data))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return m, false, err
	}
	defer tx.Rollback()

	var previous []byte
	var id string
	err = tx.QueryRowContext(ctx, "SELECT id,request_hash FROM messages WHERE sender=? AND request_key=?", sender, key).Scan(&id, &previous)
	if err == nil {
		if !bytes.Equal(previous, hash) {
			return m, false, ErrConflict
		}
		m, err = messageByID(ctx, tx, sender, id)
		return m, false, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return m, false, err
	}

	m = agora.Message{
		ID:        "msg_" + rand.Text(),
		Sender:    sender,
		Body:      req.Body,
		ReplyTo:   req.ReplyTo,
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	}
	if req.ReplyTo != "" {
		parent, err := messageByID(ctx, tx, sender, req.ReplyTo)
		if err != nil {
			return m, false, err
		}
		m.ConversationID = parent.ConversationID
		m.Participants = parent.Participants
	} else {
		m.ConversationID = "c_" + rand.Text()
		m.Participants = append(req.Recipients, sender)
		slices.Sort(m.Participants)
	}
	for _, handle := range m.Participants {
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM identities WHERE handle=? AND token_hash IS NOT NULL)`, handle).Scan(&active); err != nil {
			return m, false, err
		}
		if !active {
			return m, false, fmt.Errorf("%w: unknown or disabled participant %q", ErrInvalid, handle)
		}
		if req.ReplyTo == "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO participants(conversation,handle) VALUES (?,?)`, m.ConversationID, handle); err != nil {
				return m, false, err
			}
		}
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO messages(id,conversation,parent,sender,body,created_ms,request_key,request_hash)
        VALUES (?,?,NULLIF(?,''),?,?,?,?,?) RETURNING seq`, m.ID, m.ConversationID, m.ReplyTo, sender, m.Body, m.CreatedAt.UnixMilli(), key, hash).Scan(&m.Sequence)
	if err != nil {
		return m, false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO deliveries(id,seq,recipient)
        SELECT 'd_' || lower(hex(randomblob(16))),?,handle FROM participants WHERE conversation=? AND handle<>?`, m.Sequence, m.ConversationID, sender)
	if err != nil {
		return m, false, err
	}
	if err := tx.Commit(); err != nil {
		return m, false, err
	}
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	return m, true, nil
}

const messageColumns = `m.id,m.seq,m.conversation,coalesce(m.parent,''),m.sender,m.body,m.created_ms,
    (SELECT json_group_array(handle ORDER BY handle) FROM participants WHERE conversation=m.conversation)`

type scanner interface{ Scan(...any) error }

func scanMessage(row scanner, m *agora.Message, extra ...any) error {
	var created int64
	var participants string
	cols := []any{&m.ID, &m.Sequence, &m.ConversationID, &m.ReplyTo, &m.Sender, &m.Body, &created, &participants}
	err := row.Scan(append(cols, extra...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	m.CreatedAt = time.UnixMilli(created).UTC()
	return json.Unmarshal([]byte(participants), &m.Participants)
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func messageByID(ctx context.Context, q querier, actor, id string) (agora.Message, error) {
	row := q.QueryRowContext(ctx, "SELECT "+messageColumns+`
        FROM messages m JOIN participants p ON p.conversation=m.conversation
        WHERE m.id=? AND p.handle=?`, id, actor)
	var m agora.Message
	err := scanMessage(row, &m)
	return m, err
}

func (s *Store) Read(ctx context.Context, actor, id string) (agora.Message, error) {
	m, err := messageByID(ctx, s.db, actor, id)
	if err != nil || m.Sender != actor {
		return m, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT recipient,ack_ms FROM deliveries WHERE seq=? ORDER BY recipient", m.Sequence)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var r agora.Receipt
		var ms sql.NullInt64
		if err := rows.Scan(&r.Recipient, &ms); err != nil {
			return m, err
		}
		if ms.Valid {
			t := time.UnixMilli(ms.Int64).UTC()
			r.AcknowledgedAt = &t
		}
		m.Receipts = append(m.Receipts, r)
	}
	return m, rows.Err()
}

func (s *Store) History(ctx context.Context, actor, conversation string, after int64, limit int) ([]agora.Message, error) {
	var member bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM participants WHERE conversation=? AND handle=?)", conversation, actor).Scan(&member); err != nil {
		return nil, err
	}
	if !member {
		return nil, ErrNotFound
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+messageColumns+` FROM messages m
        WHERE m.conversation=? AND m.seq>? ORDER BY m.seq LIMIT ?`, conversation, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agora.Message{}
	for rows.Next() {
		var m agora.Message
		if err := scanMessage(rows, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
