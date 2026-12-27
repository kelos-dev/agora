package mailbox

import (
	"crypto/sha256"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kelos-dev/agora"
)

func TestKelosRetirement(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mail.db")
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	first, second := open(), open()
	session := agora.KelosSession{UID: "uid", Namespace: "team", Name: "worker"}
	hash := sha256.Sum256([]byte("worker"))
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, _, err := first.ProvisionSession(ctx, session, hash); err != nil && !errors.Is(err, ErrSessionConflict) {
			t.Error(err)
		}
	})
	wg.Go(func() {
		if err := second.RetireSession(ctx, session.UID); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	if err := first.RetireSession(ctx, "unknown"); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	for _, uid := range []string{"uid", "unknown"} {
		session.UID = uid
		if _, _, err := reopened.ProvisionSession(ctx, session, hash); !errors.Is(err, ErrSessionConflict) {
			t.Fatalf("provisioned retired UID %s: %v", uid, err)
		}
	}
	if got, err := reopened.Agents(ctx); err != nil || len(got) != 0 {
		t.Fatalf("active mailboxes after retirement: %v, %v", got, err)
	}
}

func TestKelosUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "mail.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	human, err := s.Create(ctx, agora.Agent{Handle: "tester", Kind: "human"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("DROP TABLE kelos_sessions"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	session := agora.KelosSession{UID: "uid", Namespace: "team", Name: "worker"}
	if err := s.RetireSession(ctx, "tester"); err != nil {
		t.Fatal(err)
	}
	if h, err := s.Authenticate(ctx, human); err != nil || h != "tester" {
		t.Fatalf("human account: %s, %v", h, err)
	}
	if _, _, err := s.ProvisionSession(ctx, session, sha256.Sum256([]byte(human))); !errors.Is(err, ErrSessionConflict) {
		t.Fatalf("adopted human account: %v", err)
	}
	hash := sha256.Sum256([]byte("worker"))
	handle, _, err := s.ProvisionSession(ctx, session, hash)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{handle, "missing"} {
		if _, err := s.Rotate(ctx, h); err == nil || !strings.Contains(err.Error(), h) {
			t.Fatalf("rotation error for %q: %v", h, err)
		}
	}
	if err := s.Disable(ctx, handle); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ProvisionSession(ctx, session, hash); !errors.Is(err, ErrSessionConflict) {
		t.Fatalf("re-enabled disabled Session: %v", err)
	}
	if _, err := s.Rotate(ctx, "tester"); err != nil {
		t.Fatal(err)
	}
}
