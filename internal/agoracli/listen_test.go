package agoracli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kelos-dev/agora"
)

func TestRegisteredListenerRecoversDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	var polls, leases, acks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/inbox":
			if polls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if acks.Load() == 1 && first.Err() == nil {
				stopFirst()
				return
			}
			if acks.Load() == 2 {
				cancel()
				return
			}
			io.WriteString(w, `[{"delivery_id":"d1"}]`)
		case "/v1/deliveries/receive":
			var req agora.ReceiveRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeliveryID != "d1" {
				t.Error("expected a claim for the oldest delivery")
			}
			n := leases.Add(1)
			expires := time.Now().Add(time.Minute)
			if n == 1 {
				expires = time.Now().Add(-time.Second)
			}
			json.NewEncoder(w).Encode(agora.Lease{
				Delivery: agora.Delivery{ID: "d1", LeaseExpiresAt: &expires, Message: agora.Message{Body: "private body"}},
				Token:    fmt.Sprintf("secret-%d", n),
			})
		case "/v1/deliveries/d1/ack":
			n := acks.Add(1)
			var ack agora.Acknowledgement
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil || ack.Token != fmt.Sprintf("secret-%d", n+2) {
				t.Errorf("acknowledgement %d used the wrong lease", n)
			}
			if n == 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	client, err := agora.NewClient(srv.URL, "token", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	cli := CLI{Client: client, Err: &diagnostics}
	config := MailboxConfig{Server: srv.URL, StateDir: t.TempDir()}
	attempts := 0
	handler := func(ctx context.Context, d agora.Delivery) error {
		attempts++
		if attempts == 1 {
			return errors.New("handler unavailable")
		}
		return nil
	}
	if err := config.Listen(first, cli, handler); !errors.Is(err, context.Canceled) {
		t.Fatalf("listener did not recover from a stale lease: %v", err)
	}
	if err := config.Listen(ctx, cli, handler); !errors.Is(err, context.Canceled) || leases.Load() != 4 || acks.Load() != 2 || attempts != 2 {
		t.Fatalf("listener stopped with %d leases, %d attempts, %d acknowledgements: %v", leases.Load(), attempts, acks.Load(), err)
	}
	logs := diagnostics.String()
	for _, operation := range []string{"receive", "deliver", "ack"} {
		if !strings.Contains(logs, "operation="+operation) {
			t.Errorf("missing %s retry diagnostic: %s", operation, logs)
		}
	}
	if strings.Count(logs, "delivery_id=d1") != 3 || strings.Contains(logs, "secret-") || strings.Contains(logs, "private body") {
		t.Errorf("unexpected retry diagnostics: %s", logs)
	}
}

func TestListenAcknowledgesOnlyAcceptedInput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX test program")
	}
	for _, tc := range []struct {
		name, exit string
		ackStatus  int
	}{
		{"accepted", "0", http.StatusNoContent},
		{"rejected", "1", 0},
		{"expired lease", "0", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "receiver")
			program := `#!/bin/sh
test -z "${AGORA_TOKEN+x}" && test -z "${AGORA_ENROLLMENT_TOKEN+x}" && test -z "${AGORA_KELOS_PROVISIONING_TOKEN+x}" && test -z "${AGORA_MESSAGE_COUNTS_TOKEN+x}" && test "$QUEUE" = inbox || exit 2
cat
exit ` + tc.exit + "\n"
			if err := os.WriteFile(path, []byte(program), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			acknowledged := make(chan bool, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/deliveries/receive":
					expires := time.Now().Add(time.Minute)
					json.NewEncoder(w).Encode(agora.Lease{
						Delivery: agora.Delivery{ID: "d1", LeaseExpiresAt: &expires, Message: agora.Message{Body: "$(whoami)"}},
						Token:    "secret",
					})
				case "/v1/deliveries/d1/ack":
					var a agora.Acknowledgement
					if err := json.NewDecoder(r.Body).Decode(&a); err != nil || a.Token != "secret" {
						t.Error("missing token")
					}
					acknowledged <- true
					if tc.ackStatus == http.StatusConflict {
						w.WriteHeader(http.StatusConflict)
					} else {
						w.WriteHeader(http.StatusNoContent)
						cancel()
					}
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			client, err := agora.NewClient(srv.URL, "token", srv.Client())
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			cli := CLI{Client: client, In: strings.NewReader(""), Out: &out, Err: io.Discard}
			env := []string{"AGORA_TOKEN=token", "AGORA_ENROLLMENT_TOKEN=secret", "AGORA_KELOS_PROVISIONING_TOKEN=controller", "AGORA_MESSAGE_COUNTS_TOKEN=observer", "QUEUE=inbox"}
			handler, err := NewExecHandler(path, env, cli.Out, cli.Err)
			if err != nil {
				t.Fatal(err)
			}
			err = (MailboxConfig{}).Listen(ctx, cli, handler)
			if err == nil || ctx.Err() == context.DeadlineExceeded {
				t.Fatalf("listen: %v", err)
			}
			if (len(acknowledged) == 1) != (tc.ackStatus != 0) {
				t.Fatalf("unexpected ack count %d", len(acknowledged))
			}
			if tc.ackStatus == http.StatusConflict {
				var api *agora.APIError
				if !errors.As(err, &api) || api.Status != tc.ackStatus || !strings.Contains(err.Error(), "d1") {
					t.Fatalf("expected delivery ID and lease conflict, got %v", err)
				}
			}
			var d agora.Delivery
			if json.Unmarshal(out.Bytes(), &d) != nil || d.ID != "d1" || d.Message.Body != "$(whoami)" || bytes.Contains(out.Bytes(), []byte("secret")) {
				t.Fatal("unexpected receiver input")
			}
		})
	}
}
