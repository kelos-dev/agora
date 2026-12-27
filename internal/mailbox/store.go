// Package mailbox implements durable, per-recipient delivery for a single Agora server.
package mailbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/kelos-dev/agora"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

var (
	ErrInvalid      = errors.New("invalid request")
	ErrUnauthorized = errors.New("invalid credentials")
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("idempotency key already used for another request")
	ErrLease        = errors.New("invalid or expired lease")
	handlePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
)

type Store struct {
	db      *sql.DB
	mu      sync.Mutex
	changed chan struct{}
}

func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	// Serialize short transactions. Long polls release the connection before waiting.
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, changed: make(chan struct{})}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func digest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Create returns the credential once. A disabled handle stays reserved.
func (s *Store) Create(ctx context.Context, a agora.Agent) (string, error) {
	if !handlePattern.MatchString(a.Handle) || (a.Kind != "agent" && a.Kind != "human") {
		return "", fmt.Errorf("%w: expected a lowercase handle and kind agent or human", ErrInvalid)
	}
	token := rand.Text()
	_, err := s.db.ExecContext(ctx, `INSERT INTO identities(handle,kind,description,token_hash) VALUES (?,?,?,?)`, a.Handle, a.Kind, a.Description, digest(token))
	if err != nil {
		return "", err
	}
	return token, nil
}

func agentHandle(hash [sha256.Size]byte) string {
	id := sha256.Sum256(hash[:])
	return fmt.Sprintf("agent-%x", id[:12])
}

// Register uses the same handle on retry, even when the first response was
// lost. A retry must never restore a revoked or rotated credential.
func (s *Store) Register(ctx context.Context, hash [sha256.Size]byte, description string) (handle string, created bool, err error) {
	handle = agentHandle(hash)
	res, err := s.db.ExecContext(ctx, `INSERT INTO identities(handle,kind,description,token_hash)
		VALUES (?, 'agent', ?, ?) ON CONFLICT DO NOTHING`, handle, description, hash[:])
	if err != nil {
		return "", false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", false, err
	}
	if n == 1 {
		return handle, true, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT handle FROM identities WHERE handle=? AND token_hash=?
		AND NOT EXISTS (SELECT 1 FROM kelos_sessions WHERE handle=identities.handle)`, handle, hash[:]).Scan(&handle)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrUnauthorized
	}
	return handle, false, err
}

// Rotate replaces a credential and enables the identity for unmanaged mailboxes.
func (s *Store) Rotate(ctx context.Context, handle string) (string, error) {
	token := rand.Text()
	if err := s.setCredential(ctx, handle, digest(token)); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) Disable(ctx context.Context, handle string) error {
	return s.setCredential(ctx, handle, nil)
}

func (s *Store) setCredential(ctx context.Context, handle string, hash []byte) error {
	res, err := s.db.ExecContext(ctx, `UPDATE identities SET token_hash=? WHERE handle=?
		AND (? IS NULL OR NOT EXISTS (SELECT 1 FROM kelos_sessions WHERE handle=identities.handle))`, hash, handle, hash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if hash != nil {
			return fmt.Errorf("cannot rotate %q: %w or managed by Kelos", handle, ErrNotFound)
		}
		return ErrNotFound
	}
	return nil
}

func (s *Store) Authenticate(ctx context.Context, token string) (string, error) {
	var handle string
	err := s.db.QueryRowContext(ctx, "SELECT handle FROM identities WHERE token_hash=?", digest(token)).Scan(&handle)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnauthorized
	}
	return handle, err
}

func (s *Store) Agents(ctx context.Context) ([]agora.Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT handle,kind,description,
		coalesce(namespace,''),coalesce(name,''),coalesce(uid,'')
		FROM identities LEFT JOIN kelos_sessions USING(handle)
		WHERE token_hash IS NOT NULL ORDER BY handle`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agora.Agent{}
	for rows.Next() {
		var a agora.Agent
		var session agora.KelosSession
		if err := rows.Scan(&a.Handle, &a.Kind, &a.Description, &session.Namespace, &session.Name, &session.UID); err != nil {
			return nil, err
		}
		if session.UID != "" {
			a.KelosSession = &session
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
