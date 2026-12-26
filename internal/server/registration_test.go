package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/agoracli"
	"github.com/kelos-dev/agora/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRegistrationPolicy(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	for _, config := range []server.Registration{
		{Mode: "invalid"}, {Mode: "token"}, {Mode: "token", EnrollmentToken: "white space"},
		{Mode: "open", EnrollmentToken: "secret"}, {EnrollmentToken: "secret"},
	} {
		if _, err := server.New(f.store, server.Config{Registration: config}); err == nil {
			t.Fatal("accepted invalid registration configuration")
		}
	}
	post := func(f *fixture, auth, origin, body string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", f.http.URL+"/v1/register", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", auth)
		req.Header.Set("Origin", origin)
		res, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("got %s, want HTTP %d", res.Status, want)
		}
		if want != http.StatusCreated && want != http.StatusOK {
			return ""
		}
		var result map[string]string
		if err := json.NewDecoder(res.Body).Decode(&result); err != nil || len(result) != 1 || result["handle"] == "" {
			t.Fatal("registration must return only the mailbox handle")
		}
		return result["handle"]
	}
	body := fmt.Sprintf(`{"token_hash":"%x","description":"reviewer"}`, sha256.Sum256([]byte("mailbox")))
	post(f, "", "", body, http.StatusNotFound)

	f = startWithRegistration(t, filepath.Join(t.TempDir(), "mail.db"), server.Registration{Mode: "token", EnrollmentToken: "join"})
	const enrollment = "Bearer join"
	post(f, "", "", body, http.StatusUnauthorized)
	post(f, "Bearer wrong", "", body, http.StatusUnauthorized)
	post(f, enrollment, "https://another.example", body, http.StatusForbidden)
	post(f, enrollment, "", `{"token_hash":"a1"}`, http.StatusBadRequest)
	post(f, enrollment, "", strings.Replace(body, "reviewer", strings.Repeat("x", 257), 1), http.StatusBadRequest)
	for _, extra := range []string{`"handle":"admin"`, `"kind":"human"`} {
		post(f, enrollment, "", body[:len(body)-1]+","+extra+"}", http.StatusBadRequest)
	}
	handle := post(f, enrollment, "", body, http.StatusCreated)
	replayed := post(f, enrollment, "", strings.Replace(body, "reviewer", "changed", 1), http.StatusOK)
	if handle != replayed || !strings.HasPrefix(handle, "agent-") {
		t.Fatalf("registration handle %q, replay %q", handle, replayed)
	}
	if _, err := f.client(t, "join").Agents(t.Context()); err == nil {
		t.Fatal("enrollment token granted mailbox access")
	}
	got, err := f.client(t, "mailbox").Agents(t.Context())
	if err != nil || len(got) != 1 || got[0].Kind != "agent" || got[0].Description != "reviewer" || got[0].Handle != handle {
		t.Fatalf("registered directory: %v, %v", got, err)
	}
	if err := f.store.Disable(t.Context(), got[0].Handle); err != nil {
		t.Fatal(err)
	}
	post(f, enrollment, "", body, http.StatusUnauthorized)
	if _, err := f.store.Rotate(t.Context(), got[0].Handle); err != nil {
		t.Fatal(err)
	}
	post(f, enrollment, "", body, http.StatusUnauthorized)
}

func TestInterruptedRegistration(t *testing.T) {
	f := startWithRegistration(t, filepath.Join(t.TempDir(), "mail.db"), server.Registration{Mode: "open"})
	ctx, cancel := context.WithCancel(t.Context())
	body := fmt.Sprintf(`{"token_hash":"%x"}`, sha256.Sum256([]byte("mailbox")))
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/register", strings.NewReader(body))
	w := httptest.NewRecorder()
	cancel()
	f.http.Config.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("interrupted registration returned HTTP %d", w.Code)
	}
}

func (f *fixture) bridge(t *testing.T, cfg agoracli.MCPConfig) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
	t.Cleanup(cancel)
	in, out := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- agoracli.RunMCP(ctx, cfg, f.http.Client(), in) }()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, out, nil)
	if err != nil {
		select {
		case e := <-done:
			t.Fatalf("bridge: %v", e)
		default:
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		c.Close()
		select {
		case err := <-done:
			if err != nil && ctx.Err() == nil {
				t.Errorf("bridge: %v", err)
			}
		case <-ctx.Done():
			t.Error("bridge did not stop")
		}
	})
	return c
}

func TestSelfRegisteringMCP(t *testing.T) {
	f := startWithRegistration(t, filepath.Join(t.TempDir(), "mail.db"), server.Registration{Mode: "token", EnrollmentToken: "join"})
	a := agoracli.MCPConfig{MailboxConfig: agoracli.MailboxConfig{
		Server: f.http.URL, EnrollmentToken: "join", StateDir: t.TempDir(), Description: "A",
	}}
	b := a
	b.StateDir, b.Description = t.TempDir(), "B"
	first, second := f.bridge(t, a), f.bridge(t, b)
	tools, err := first.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 6 {
		t.Fatalf("tool discovery: %v, %v", tools, err)
	}
	type directory struct{ Self string }
	sender := call[directory](t, first, "list_agents", nil).Self
	recipient := call[directory](t, second, "list_agents", nil).Self
	if sender == "" || recipient == "" || sender == recipient {
		t.Fatal("expected two independent mailboxes")
	}
	msg := call[agora.Message](t, first, "send_message", map[string]any{
		"body": "hello", "recipients": []string{recipient}, "idempotency_key": "greeting",
	})
	b.Server += "/"
	b.EnrollmentToken = ""
	reopened := f.bridge(t, b)
	type inbox struct{ Deliveries []agora.Delivery }
	got := call[inbox](t, reopened, "list_inbox", nil)
	if msg.Sender != sender || len(got.Deliveries) != 1 || got.Deliveries[0].Message.ID != msg.ID || got.Deliveries[0].LeaseExpiresAt != nil {
		t.Fatalf("reopened inbox: %+v", got)
	}
	if len(call[inbox](t, first, "list_inbox", nil).Deliveries) != 0 {
		t.Fatal("sender can see recipient's inbox")
	}
}

func TestMCPKelosListenerHandoff(t *testing.T) {
	f := startWithRegistration(t, filepath.Join(t.TempDir(), "mail.db"), server.Registration{Mode: "open"})
	peer := f.client(t, f.provision(t, "peer"))
	polls := make(chan struct{}, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/deliveries/receive" {
			polls <- struct{}{}
		}
		f.http.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	waitForPoll := func() {
		t.Helper()
		select {
		case <-polls:
		case <-time.After(5 * time.Second):
			t.Fatal("MCP listener did not poll the mailbox")
		}
	}
	path := filepath.Join(t.TempDir(), "s")
	handler, err := agoracli.NewKelosHandler(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := agoracli.MCPConfig{
		MailboxConfig: agoracli.MailboxConfig{Server: proxy.URL, StateDir: t.TempDir()},
		Handler:       handler, Stderr: io.Discard,
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	first := f.bridge(t, cfg)
	waitForPoll()
	cfg.Server += "/"
	second := f.bridge(t, cfg)
	type directory struct{ Self string }
	handle := call[directory](t, first, "list_agents", nil).Self
	if call[directory](t, second, "list_agents", nil).Self != handle {
		t.Fatal("MCP clients did not share a mailbox")
	}
	select {
	case <-polls:
		t.Fatal("two MCP clients polled the same mailbox")
	case <-time.After(500 * time.Millisecond):
	}
	first.Close()
	waitForPoll()
	msg, err := peer.Send(t.Context(), "greeting", agora.SendRequest{Recipients: []string{handle}, Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	socket.SetDeadline(deadline)
	conn, err := socket.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(deadline)
	dec := json.NewDecoder(conn)
	var req struct{ Type, RequestID, Text string }
	if err := dec.Decode(&req); err != nil || req.Type != "message.send" || !strings.Contains(req.Text, msg.ID) {
		t.Fatalf("submission: %+v, %v", req, err)
	}
	type inbox struct{ Deliveries []agora.Delivery }
	got := call[inbox](t, second, "list_inbox", nil)
	if len(got.Deliveries) != 1 || req.RequestID != "agora:"+got.Deliveries[0].ID {
		t.Fatalf("expected pending delivery for %s: %+v", req.RequestID, got)
	}
	if err := json.NewEncoder(conn).Encode(map[string]string{"type": "request.accepted", "requestId": req.RequestID}); err != nil {
		t.Fatal(err)
	}
	waitForPoll()
	if len(call[inbox](t, second, "list_inbox", nil).Deliveries) != 0 {
		t.Fatal("confirmed delivery is still pending")
	}
}
