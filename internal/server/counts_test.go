package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/server"
)

const countsPath = "/v1/message-counts"

func countsRequest(t *testing.T, h http.Handler, method, path, token, body string, want int) string {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, want, w.Body)
	}
	if path == countsPath && want != http.StatusNotFound && w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("message counts response is cacheable")
	}
	return strings.TrimSpace(w.Body.String())
}

func TestMessageCountsAuthority(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	mailboxToken := f.provision(t, "alice")
	const body = `{"descriptions":["Worker A"]}`
	countsRequest(t, f.http.Config.Handler, "POST", countsPath, "observer", body, 404)

	reg := server.Registration{Mode: "token", EnrollmentToken: "join"}
	for _, cfg := range []server.Config{
		{MessageCountsToken: "observer"},
		{MessageCountsPrefix: "Worker "},
		{MessageCountsToken: "observer", MessageCountsPrefix: "   "},
		{MessageCountsToken: "observer", MessageCountsPrefix: strings.Repeat("x", 257)},
		{MessageCountsToken: "white space", MessageCountsPrefix: "Worker "},
		{MessageCountsToken: "join", MessageCountsPrefix: "Worker ", Registration: reg},
		{MessageCountsToken: mailboxToken, MessageCountsPrefix: "Worker "},
	} {
		if _, err := server.New(f.store, cfg); err == nil {
			t.Fatal("accepted invalid message counts configuration")
		}
	}

	h, err := server.New(f.store, server.Config{MessageCountsToken: "observer", MessageCountsPrefix: "Worker ", Registration: reg})
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "wrong", "join", mailboxToken} {
		countsRequest(t, h, "POST", countsPath, token, body, 401)
	}
	countsRequest(t, h, "GET", "/v1/agents", "observer", "", 401)
	countsRequest(t, h, "POST", "/v1/messages", "observer", "{}", 401)
	countsRequest(t, h, "POST", "/mcp", "observer", "{}", 401)
	hashBody := func(token string) string {
		return fmt.Sprintf(`{"token_hash":"%x"}`, sha256.Sum256([]byte(token)))
	}
	countsRequest(t, h, "POST", "/v1/register", "observer", hashBody("other"), 401)
	countsRequest(t, h, "POST", "/v1/register", "join", hashBody("observer"), 400)
	countsRequest(t, h, "POST", "/v1/register", "join", hashBody("other"), 201)
	countsRequest(t, h, "POST", countsPath, "other", body, 401)
	countsRequest(t, h, "GET", "/v1/agents", mailboxToken, "", 200)
}

func TestMessageCountsFilter(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	h, err := server.New(f.store, server.Config{MessageCountsToken: "observer", MessageCountsPrefix: "Worker "})
	if err != nil {
		t.Fatal(err)
	}
	labels := make([]string, 201)
	for i := range labels {
		labels[i] = fmt.Sprintf("Worker %d", i)
	}
	labels[0] = "Worker " + strings.Repeat("x", 249)
	filter := func(labels []string) string {
		data, err := json.Marshal(map[string][]string{"descriptions": labels})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, body := range []string{
		`{}`, `{"descriptions":[]}`, `{"descriptions":[" "]}`, `{"descriptions":["Worker A","Worker A"]}`,
		`{"descriptions":["Worker A"],"all":true}`, filter(labels), filter([]string{labels[0] + "x"}),
	} {
		countsRequest(t, h, "POST", countsPath, "observer", body, 400)
	}
	for _, body := range []string{filter(labels[:200]), filter([]string{"Outside"})} {
		if got := countsRequest(t, h, "POST", countsPath, "observer", body, 200); got != `{"agents":[],"pairs":[]}` {
			t.Fatalf("empty result: %s", got)
		}
	}
}

func TestMessageCountsDeadline(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	h, err := server.New(f.store, server.Config{MessageCountsToken: "observer", MessageCountsPrefix: "Worker "})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "POST", countsPath, strings.NewReader(`{"descriptions":["Worker A"]}`))
	r.Header.Set("Authorization", "Bearer observer")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "message counts query timed out") {
		t.Fatalf("expired query returned %d: %s", w.Code, w.Body)
	}
}

func TestMessageCountsSnapshot(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	ctx := t.Context()
	create := func(handle, kind, description string) string {
		t.Helper()
		token, err := f.store.Create(ctx, agora.Agent{Handle: handle, Kind: kind, Description: description})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	alice := f.client(t, create("a", "agent", "Worker A"))
	bob := f.client(t, create("b", "agent", "Worker B"))
	create("c", "agent", "Worker C")
	create("idle", "agent", "Worker Idle")
	create("unrequested", "agent", "Worker D")
	outside := f.client(t, create("outside", "agent", "worker E"))
	create("human", "human", "Worker H")
	create("duplicate", "agent", "Worker X")
	create("other", "agent", "Worker X")
	create("mixed", "agent", "Worker Y")
	create("person", "human", "Worker Y")
	create("disabled", "agent", "Worker Z")
	group := agora.SendRequest{
		Recipients: []string{"b", "c", "b", "unrequested", "outside", "human", "duplicate", "mixed", "disabled"},
		Body:       "private group message",
	}
	m, err := alice.Send(ctx, "group", group)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Send(ctx, "group", group); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.Send(ctx, "reply", agora.SendRequest{ReplyTo: m.ID, Body: "private reply"}); err != nil {
		t.Fatal(err)
	}
	if _, err := outside.Send(ctx, "reply", agora.SendRequest{ReplyTo: m.ID, Body: "outside reply"}); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Send(ctx, "direct", agora.SendRequest{Recipients: []string{"b"}, Body: "private message"}); err != nil {
		t.Fatal(err)
	}
	lease, err := bob.Receive(ctx, agora.ReceiveRequest{})
	if err != nil || lease == nil {
		t.Fatalf("receive: %v", err)
	}
	if err := bob.Ack(ctx, lease.ID, lease.Token); err != nil {
		t.Fatal(err)
	}
	if lease, err := alice.Receive(ctx, agora.ReceiveRequest{}); err != nil || lease == nil {
		t.Fatalf("receive: %v", err)
	}
	if err := f.store.Disable(ctx, "disabled"); err != nil {
		t.Fatal(err)
	}

	h, err := server.New(f.store, server.Config{MessageCountsToken: "observer", MessageCountsPrefix: "Worker "})
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"descriptions":["Worker A","Worker B","Worker C","Worker Idle","Worker D ","worker E","Worker H","Worker X","Worker Y","Worker Z"]}`
	got := countsRequest(t, h, "POST", countsPath, "observer", body, 200)
	const want = `{
		"agents":[{"handle":"a","description":"Worker A"},{"handle":"b","description":"Worker B"},
		          {"handle":"c","description":"Worker C"},{"handle":"idle","description":"Worker Idle"}],
		"pairs":[{"sender":"a","recipient":"b","count":2},{"sender":"a","recipient":"c","count":1},
		         {"sender":"b","recipient":"a","count":1},{"sender":"b","recipient":"c","count":1}]
	}`
	var actual, expected any
	if json.Unmarshal([]byte(got), &actual) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(actual, expected) {
		t.Fatalf("unexpected counts response: %s", got)
	}
}
