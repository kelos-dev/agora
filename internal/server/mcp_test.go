package server_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/mailbox"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func (f *fixture) connect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:             f.http.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: bearerTransport{token, f.http.Client().Transport}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func call[T any](t *testing.T, session *mcp.ClientSession, name string, args map[string]any) T {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || result.StructuredContent == nil {
		t.Fatalf("%s: %+v", name, result.Content)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMCPMailbox(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	alice := f.connect(t, f.provision(t, "alice"))
	bobToken := f.provision(t, "bob")
	bob := f.connect(t, bobToken)
	carol := f.connect(t, f.provision(t, "carol"))

	directory := call[struct {
		Self   string
		Agents []agora.Agent
	}](t, alice, "list_agents", nil)
	if directory.Self != "alice" || len(directory.Agents) != 3 || directory.Agents[1].Handle != "bob" {
		t.Fatalf("directory: %+v", directory)
	}
	send := map[string]any{"recipients": []string{"bob", "carol"}, "body": "Review?", "idempotency_key": "review"}
	m := call[agora.Message](t, alice, "send_message", send)
	replay := call[agora.Message](t, alice, "send_message", send)
	if m.ID == "" || m.ID != replay.ID || m.Sender != "alice" {
		t.Fatalf("send: %+v replay: %+v", m, replay)
	}

	type pending struct{ Deliveries []agora.Delivery }
	inbox := call[pending](t, bob, "list_inbox", nil)
	if len(inbox.Deliveries) != 1 || inbox.Deliveries[0].Message.ID != m.ID || inbox.Deliveries[0].LeaseExpiresAt != nil {
		t.Fatalf("inbox: %+v", inbox)
	}
	read := map[string]any{"message_id": m.ID}
	if got := call[agora.Message](t, bob, "read_message", read); got.Body != "Review?" || len(got.Receipts) != 0 {
		t.Fatalf("read: %+v", got)
	}
	reply := call[agora.Message](t, bob, "reply_message", map[string]any{
		"message_id": m.ID, "body": "Done", "idempotency_key": "review",
	})
	if reply.ReplyTo != m.ID || reply.Sender != "bob" || reply.ConversationID != m.ConversationID || !slices.Equal(reply.Participants, m.Participants) {
		t.Fatalf("reply: %+v", reply)
	}
	page := map[string]any{"conversation_id": m.ConversationID, "after": m.Sequence, "limit": 1}
	history := call[struct{ Messages []agora.Message }](t, carol, "get_conversation", page)
	if len(history.Messages) != 1 || history.Messages[0].ID != reply.ID {
		t.Fatalf("history: %+v", history)
	}
	got := call[pending](t, carol, "list_inbox", map[string]any{"limit": 1})
	if len(got.Deliveries) != 1 || got.Deliveries[0].Message.ID != m.ID {
		t.Fatalf("first page: %+v", got)
	}

	receiver := f.client(t, bobToken)
	lease, err := receiver.Receive(t.Context(), agora.ReceiveRequest{DeliveryID: inbox.Deliveries[0].ID})
	if err != nil || lease == nil {
		t.Fatalf("receiver could not claim delivery: %v", err)
	}
	if err := receiver.Ack(t.Context(), lease.ID, lease.Token); err != nil {
		t.Fatal(err)
	}
	if got := call[pending](t, bob, "list_inbox", nil); len(got.Deliveries) != 0 {
		t.Fatalf("acknowledged delivery still pending: %+v", got)
	}
	sent := call[agora.Message](t, alice, "read_message", read)
	if len(sent.Receipts) != 2 || sent.Receipts[0].AcknowledgedAt == nil || sent.Receipts[1].AcknowledgedAt != nil {
		t.Fatalf("receipts: %+v", sent.Receipts)
	}
}

func TestMCPToolsAndAuthentication(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	token := f.provision(t, "alice")
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_agents","arguments":{}}}`
	for _, tc := range []struct {
		auth, origin string
		want         int
	}{
		{"", "", http.StatusUnauthorized},
		{"Bearer invalid", "", http.StatusUnauthorized},
		{"Bearer " + token, "https://other.example", http.StatusForbidden},
		{"Bearer " + token, "", http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.http.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		// A local TLS proxy can preserve the public host on its loopback connection.
		req.Host = "agora.example.com"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", tc.auth)
		req.Header.Set("Origin", tc.origin)
		resp, err := f.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("got %s, want %d", resp.Status, tc.want)
		}
	}

	session := f.connect(t, token)
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"list_agents": true, "read_message": true, "get_conversation": true, "list_inbox": true,
		"send_message": false, "reply_message": false,
	}
	for _, tool := range list.Tools {
		readOnly, ok := want[tool.Name]
		if !ok || tool.Annotations == nil || tool.Annotations.ReadOnlyHint != readOnly {
			t.Fatalf("unexpected tool: %+v", tool)
		}
		if !readOnly && !tool.Annotations.IdempotentHint {
			t.Errorf("%s must be safe to retry", tool.Name)
		}
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing tools: %v", want)
	}

	if _, err := f.store.Rotate(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ListTools(t.Context(), nil); err == nil || !strings.Contains(err.Error(), http.StatusText(http.StatusUnauthorized)) {
		t.Fatalf("expected 401 after token rotation, got %v", err)
	}
}

func TestMCPToolErrors(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	token := f.provision(t, "alice")
	alice := f.connect(t, token)
	f.provision(t, "bob")
	outsider := f.connect(t, f.provision(t, "carol"))
	m, err := f.client(t, token).Send(t.Context(), "one", agora.SendRequest{Recipients: []string{"bob"}, Body: "private"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		who  *mcp.ClientSession
		name string
		args map[string]any
		want string
	}{
		{outsider, "read_message", map[string]any{"message_id": m.ID}, mailbox.ErrNotFound.Error()},
		{outsider, "get_conversation", map[string]any{"conversation_id": m.ConversationID}, mailbox.ErrNotFound.Error()},
		{outsider, "reply_message", map[string]any{"message_id": m.ID, "body": "hello", "idempotency_key": "two"}, mailbox.ErrNotFound.Error()},
		{alice, "send_message", map[string]any{"recipients": []string{"bob"}, "body": "different", "idempotency_key": "one"}, mailbox.ErrConflict.Error()},
		{alice, "list_inbox", map[string]any{"limit": 0}, mailbox.ErrInvalid.Error()},
		{alice, "get_conversation", map[string]any{"conversation_id": m.ConversationID, "after": -1}, mailbox.ErrInvalid.Error()},
		{alice, "send_message", map[string]any{"recipients": []string{"bob"}, "body": "hello"}, "idempotency_key"},
		{alice, "send_message", map[string]any{"sender": "carol", "recipients": []string{"bob"}, "body": "hello", "idempotency_key": "two"}, "sender"},
		{alice, "reply_message", map[string]any{"message_id": m.ID, "recipients": []string{"carol"}, "body": "hello", "idempotency_key": "three"}, "recipients"},
	} {
		result, err := tc.who.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
		if err != nil || !result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s: want %v, got %+v, %v", tc.name, tc.want, result, err)
		}
		msg, ok := result.Content[0].(*mcp.TextContent)
		if !ok || !strings.Contains(msg.Text, tc.want) {
			t.Fatalf("%s: want error containing %q, got %+v", tc.name, tc.want, result.Content[0])
		}
	}
}
