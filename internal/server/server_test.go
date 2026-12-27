package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/agoracli"
	"github.com/kelos-dev/agora/internal/mailbox"
	"github.com/kelos-dev/agora/internal/server"
)

type fixture struct {
	store *mailbox.Store
	http  *httptest.Server
}

func start(t *testing.T, path string) *fixture {
	t.Helper()
	return startWithRegistration(t, path, server.Registration{})
}

func startWithRegistration(t *testing.T, path string, registration server.Registration) *fixture {
	t.Helper()
	store, err := mailbox.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := server.New(store, server.Config{Registration: registration})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{store, httptest.NewServer(handler)}
	t.Cleanup(f.close)
	return f
}

func (f *fixture) close() {
	f.http.Close()
	f.store.Close()
}

func (f *fixture) provision(t *testing.T, name string) string {
	t.Helper()
	token, err := f.store.Create(t.Context(), agora.Agent{Handle: name, Kind: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (f *fixture) client(t *testing.T, token string) *agora.Client {
	t.Helper()
	c, err := agora.NewClient(f.http.URL, token, f.http.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func status(t *testing.T, err error, want int) {
	t.Helper()
	var e *agora.APIError
	if !errors.As(err, &e) || e.Status != want {
		t.Fatalf("expected HTTP %d, got %v", want, err)
	}
}

func TestIndependentDeliveryAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mail.db")
	ctx := t.Context()
	f := start(t, path)
	aliceToken := f.provision(t, "alice")
	bobToken := f.provision(t, "bob")
	carolToken := f.provision(t, "carol")
	alice, bob := f.client(t, aliceToken), f.client(t, bobToken)
	req := agora.SendRequest{Recipients: []string{"bob", "carol"}, Body: "review please"}
	m, err := alice.Send(ctx, "review", req)
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := bob.Inbox(ctx, 0, 5)
	if err != nil || len(inbox) != 1 || inbox[0].LeaseExpiresAt != nil {
		t.Fatalf("inbox: %v %v", inbox, err)
	}
	l, err := bob.Receive(ctx, agora.ReceiveRequest{DeliveryID: inbox[0].ID})
	if err != nil || l == nil || l.Message.ID != m.ID || l.Token == "" {
		t.Fatalf("receive: %v %v", l, err)
	}
	for range 2 {
		if err := bob.Ack(ctx, l.ID, l.Token); err != nil {
			t.Fatal(err)
		}
	}
	reply, err := bob.Send(ctx, "review", agora.SendRequest{ReplyTo: m.ID, Body: "looks good"})
	if err != nil || reply.ConversationID != m.ConversationID || !slices.Equal(m.Participants, reply.Participants) {
		t.Fatalf("reply: %v %v", reply, err)
	}
	f.close()

	f = start(t, path)
	alice, bob = f.client(t, aliceToken), f.client(t, bobToken)
	carol := f.client(t, carolToken)
	retry, err := alice.Send(ctx, "review", req)
	if err != nil || retry.ID != m.ID {
		t.Fatalf("replayed: %v %v", retry, err)
	}
	req.Body = "changed"
	_, err = alice.Send(ctx, "review", req)
	status(t, err, 409)
	original, err := alice.Read(ctx, m.ID)
	if err != nil || len(original.Receipts) != 2 || original.Receipts[0].AcknowledgedAt == nil || original.Receipts[1].AcknowledgedAt != nil {
		t.Fatalf("receipts: %v %v", original.Receipts, err)
	}
	if ds, err := bob.Inbox(ctx, 0, 10); err != nil || len(ds) != 0 {
		t.Fatalf("bob inbox: %v %v", ds, err)
	}
	l, err = carol.Receive(ctx, agora.ReceiveRequest{})
	if err != nil || l == nil || l.Message.ID != m.ID {
		t.Fatalf("offline delivery: %v %v", l, err)
	}
	ds, err := carol.Inbox(ctx, m.Sequence, 1)
	if err != nil || len(ds) != 1 || ds[0].Message.ID != reply.ID {
		t.Fatalf("paged inbox: %v %v", ds, err)
	}
	nested, err := carol.Send(ctx, "followup", agora.SendRequest{ReplyTo: reply.ID, Body: "confirmed"})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := alice.History(ctx, m.ConversationID, reply.Sequence, 5)
	if err != nil || len(ms) != 1 || ms[0].ID != nested.ID || ms[0].ReplyTo != reply.ID {
		t.Fatalf("history: %v %v", ms, err)
	}
}

func TestVisibilityAndCredentials(t *testing.T) {
	ctx := t.Context()
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	token := f.provision(t, "alice")
	alice := f.client(t, token)
	bob := f.client(t, f.provision(t, "bob"))
	eve := f.client(t, f.provision(t, "eve"))
	req := agora.SendRequest{Recipients: []string{"bob"}, Body: "quoted @eve"}
	m, err := alice.Send(ctx, "direct", req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = alice.Send(ctx, "", req)
	status(t, err, 400)
	_, err = eve.Read(ctx, m.ID)
	status(t, err, 404)
	_, err = eve.History(ctx, m.ConversationID, 0, 1)
	status(t, err, 404)
	_, err = eve.Send(ctx, "key", agora.SendRequest{Body: "intrude", ReplyTo: m.ID})
	status(t, err, 404)
	_, err = bob.Send(ctx, "key", agora.SendRequest{Body: "forward", ReplyTo: m.ID, Recipients: []string{"eve"}})
	status(t, err, 400)
	l, err := bob.Receive(ctx, agora.ReceiveRequest{})
	if err != nil || l == nil {
		t.Fatalf("receive: %v", err)
	}
	if other, err := eve.Receive(ctx, agora.ReceiveRequest{DeliveryID: l.ID}); err != nil || other != nil {
		t.Fatalf("cross-mailbox lease: %v %v", other, err)
	}
	status(t, eve.Ack(ctx, l.ID, l.Token), 409)
	if err := bob.Ack(ctx, l.ID, l.Token); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.store.Rotate(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	_, err = alice.Agents(ctx)
	status(t, err, 401)
	if err := f.store.Disable(ctx, "eve"); err != nil {
		t.Fatal(err)
	}
	_, err = eve.Agents(ctx)
	status(t, err, 401)
	agents, err := f.client(t, fresh).Agents(ctx)
	if err != nil || len(agents) != 2 {
		t.Fatalf("agents: %v %v", agents, err)
	}
	if _, err := f.store.Create(ctx, agora.Agent{Handle: "eve", Kind: "human"}); err == nil {
		t.Fatal("reused disabled handle")
	}
}

func TestInterruptedRequest(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/deliveries/receive", strings.NewReader(`{"wait_seconds":30}`))
	req.Header.Set("Authorization", "Bearer "+f.provision(t, "alice"))
	w := httptest.NewRecorder()
	cancel()
	f.http.Config.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("interrupted receive returned HTTP %d", w.Code)
	}
}

func TestSendContract(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	token := f.provision(t, "alice")
	f.provision(t, "bob")
	const body = `{"body":"hi","recipients":["bob"]}`
	for _, tc := range []struct {
		token, body string
		want        int
	}{
		{"", body, 401},
		{token, `{"sender":"eve","body":"hi","recipients":["bob"]}`, 400},
		{token, body + body, 400},
		{token, body, 201},
		{token, body, 200},
	} {
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/v1/messages", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Idempotency-Key", "one")
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("got %d, want %d", resp.StatusCode, tc.want)
		}
	}
}

func TestCLIWorkflow(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	a := f.client(t, f.provision(t, "alice"))
	b := f.client(t, f.provision(t, "bob"))
	run := func(client *agora.Client, stdin string, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		cli := agoracli.CLI{Client: client, In: strings.NewReader(stdin), Out: &out, Err: &stderr}
		if err := cli.Run(t.Context(), args); err != nil {
			t.Fatalf("%s: %v %s", args[0], err, stderr.String())
		}
		return out.String()
	}
	run(a, "", "send", "--key", "k", "bob", "hello")
	lease := run(b, "", "receive", "--json")
	var l agora.Lease
	if err := json.Unmarshal([]byte(lease), &l); err != nil || l.Token == "" {
		t.Fatal("missing lease")
	}
	if s := run(b, "", "inbox", "--json"); !strings.Contains(s, "hello") || strings.Contains(s, l.Token) {
		t.Fatal("invalid inbox projection")
	}
	run(b, lease, "ack", "--stdin")
	if s := run(b, "", "receive"); s != "" {
		t.Fatal("expected empty mailbox")
	}
	run(b, "", "reply", l.Message.ID, "world")
	if s := run(a, "", "history", l.Message.ConversationID); !strings.Contains(s, "hello") || !strings.Contains(s, "world") {
		t.Fatal("incomplete history")
	}
}
