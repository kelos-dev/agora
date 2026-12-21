package mailbox

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kelos-dev/agora"
)

func setup(t *testing.T) (*Store, map[string]string) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	tokens := map[string]string{}
	for _, h := range []string{"alice", "bob", "carol"} {
		tokens[h], err = s.Create(t.Context(), agora.Agent{Handle: h, Kind: "agent"})
		if err != nil {
			t.Fatal(err)
		}
	}
	return s, tokens
}

func TestSendIsAtomicAndRetrySafe(t *testing.T) {
	s, _ := setup(t)
	ctx := t.Context()
	req := agora.SendRequest{Recipients: []string{"bob", "unknown"}, Body: "review"}
	if _, _, err := s.Send(ctx, "alice", "key", req); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if ds, err := s.Inbox(ctx, "bob", 0, 20); err != nil || len(ds) != 0 {
		t.Fatalf("partial delivery: %v, %v", ds, err)
	}

	req.Recipients = []string{"carol", "bob", "bob"}
	sent, created, err := s.Send(ctx, "alice", "key", req)
	if err != nil || !created || !slices.Equal(sent.Participants, []string{"alice", "bob", "carol"}) {
		t.Fatalf("send: %v %t %v", sent, created, err)
	}
	if err := s.Disable(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	req.Recipients = []string{"bob", "carol"}
	retry, created, err := s.Send(ctx, "alice", "key", req)
	if err != nil || created || retry.ID != sent.ID {
		t.Fatalf("retry: %v %t %v", retry, created, err)
	}
	req.Body = "different"
	if _, _, err := s.Send(ctx, "alice", "key", req); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, _, err := s.Send(ctx, "alice", "another", req); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if ds, err := s.Inbox(ctx, "carol", 0, 20); err != nil || len(ds) != 1 {
		t.Fatalf("deliveries: %v, %v", ds, err)
	}
}

func TestReceiveOmitsDisabledSenderDescription(t *testing.T) {
	s, tokens := setup(t)
	ctx := t.Context()
	sender := agora.Agent{Handle: "peer", Kind: "agent", Description: "Reviewer"}
	if _, err := s.Create(ctx, sender); err != nil {
		t.Fatal(err)
	}
	req := agora.SendRequest{Recipients: []string{"bob"}, Body: "review"}
	if _, _, err := s.Send(ctx, sender.Handle, "key", req); err != nil {
		t.Fatal(err)
	}
	if err := s.Disable(ctx, sender.Handle); err != nil {
		t.Fatal(err)
	}
	lease, err := s.Receive(ctx, "bob", tokens["bob"], agora.ReceiveRequest{})
	if err != nil || lease == nil {
		t.Fatalf("expected a delivery after disabling the sender: %v", err)
	}
	if lease.SenderDescription != "" || lease.Message.Sender != sender.Handle || lease.Message.Body != req.Body {
		t.Fatalf("unexpected delivery: %+v", lease.Delivery)
	}
}

func TestConcurrentClaims(t *testing.T) {
	s, tokens := setup(t)
	ctx := t.Context()
	if _, _, err := s.Send(ctx, "alice", "key", agora.SendRequest{Recipients: []string{"bob"}, Body: "review"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	leases := make(chan *agora.Lease, 8)
	for range cap(leases) {
		wg.Go(func() {
			lease, err := s.Receive(ctx, "bob", tokens["bob"], agora.ReceiveRequest{})
			if err != nil {
				t.Error(err)
			}
			if lease != nil {
				leases <- lease
			}
		})
	}
	wg.Wait()
	if len(leases) != 1 {
		t.Fatalf("got %d leases, want 1", len(leases))
	}
}

func TestWaitForSendExpiryAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, tokens := setup(t)
		ctx := t.Context()
		wait := agora.ReceiveRequest{WaitSeconds: 30}
		result := make(chan *agora.Lease, 1)
		go func() {
			lease, err := s.Receive(ctx, "bob", tokens["bob"], wait)
			if err != nil {
				t.Error(err)
			}
			result <- lease
		}()
		synctest.Wait()
		sentAt := time.Now()
		if _, _, err := s.Send(ctx, "alice", "key", agora.SendRequest{Recipients: []string{"bob"}, Body: "review"}); err != nil {
			t.Fatal(err)
		}
		first := <-result
		if first == nil || !time.Now().Equal(sentAt) {
			t.Fatal("long poll did not wake on commit")
		}

		empty, err := s.Receive(ctx, "bob", tokens["bob"], wait)
		if err != nil || empty != nil || time.Since(sentAt) != 30*time.Second {
			t.Fatalf("timeout: %v %v", empty, err)
		}
		time.Sleep(10 * time.Second)
		second, err := s.Receive(ctx, "bob", tokens["bob"], wait)
		if err != nil || second == nil || second.ID != first.ID || second.Token == first.Token || time.Since(sentAt) != time.Minute {
			t.Fatalf("redelivery: %v %v", second, err)
		}
		if err := s.Ack(ctx, "bob", first.ID, first.Token); !errors.Is(err, ErrLease) {
			t.Fatalf("stale ack: %v", err)
		}
		if err := s.Ack(ctx, "bob", second.ID, second.Token); err != nil {
			t.Fatal(err)
		}

		cancelCtx, cancel := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { _, err := s.Receive(cancelCtx, "bob", tokens["bob"], wait); stopped <- err }()
		synctest.Wait()
		cancel()
		if err := <-stopped; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
