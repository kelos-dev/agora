package server_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/server"
)

const countsPath = "/v1/kelos/message-counts"

func countsRequest(t *testing.T, h http.Handler, method, path, token, body string, want int) string {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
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
	manual := f.provision(t, "alice")
	const body = `{"namespace":"team","uids":["uid-a"]}`
	countsRequest(t, f.http.Config.Handler, "POST", countsPath, "observer", body, 404)

	reg := server.Registration{Mode: "token", EnrollmentToken: "join"}
	for _, cfg := range []server.Config{
		{MessageCountsToken: "observer"},
		{MessageCountsNamespace: "team"},
		{MessageCountsToken: "observer", MessageCountsNamespace: "a.b"},
		{MessageCountsToken: "observer", MessageCountsNamespace: strings.Repeat("x", 64)},
		{MessageCountsToken: "white space", MessageCountsNamespace: "team"},
		{MessageCountsToken: "join", MessageCountsNamespace: "team", Registration: reg},
		{MessageCountsToken: "controller", MessageCountsNamespace: "team", KelosProvisioningToken: "controller"},
		{MessageCountsToken: manual, MessageCountsNamespace: "team"},
	} {
		if _, err := server.New(f.store, cfg); err == nil {
			t.Fatal("accepted invalid message counts configuration")
		}
	}

	cfg := server.Config{
		Registration: reg, KelosProvisioningToken: "controller",
		MessageCountsToken: "observer", MessageCountsNamespace: "team",
	}
	h, err := server.New(f.store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	const path = sessions + "uid-a"
	countsRequest(t, h, "PUT", path, "observer", sessionBody("worker"), 401)
	countsRequest(t, h, "PUT", path, "controller", sessionBody("observer"), 400)
	countsRequest(t, h, "PUT", path, "controller", sessionBody("worker"), 201)
	countsRequest(t, h, "DELETE", path, "observer", "", 401)
	for _, token := range []string{"", "wrong", "join", "controller", "worker", manual} {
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
	countsRequest(t, h, "GET", "/v1/agents", manual, "", 200)
	countsRequest(t, h, "DELETE", path, "controller", "", 204)

	cfg.Registration = server.Registration{Mode: "open"}
	h, err = server.New(f.store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	countsRequest(t, h, "POST", "/v1/register", "observer", hashBody("copy"), 401)
	countsRequest(t, h, "POST", "/v1/register", "", hashBody("observer"), 400)
	countsRequest(t, h, "POST", "/v1/register", "", hashBody("copy"), 201)
}

func TestMessageCountsFilter(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	h, err := server.New(f.store, server.Config{MessageCountsToken: "observer", MessageCountsNamespace: "team"})
	if err != nil {
		t.Fatal(err)
	}
	uids := make([]string, 201)
	for i := range uids {
		uids[i] = fmt.Sprintf("uid-%d", i)
	}
	uids[0] = strings.Repeat("x", 128)
	filter := func(uids []string) string {
		data, err := json.Marshal(uids)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"namespace":"team","uids":%s}`, data)
	}
	for _, body := range []string{
		`{}`, `{"uids":["uid-a"]}`, `{"namespace":"team"}`, `{"namespace":"team","uids":[]}`,
		`{"namespace":"a.b","uids":["a"]}`, `{"namespace":"team","uids":["a"],"handle":"b"}`,
		filter([]string{"-a"}), filter([]string{"a/b"}), filter([]string{"uid-a", "uid-a"}),
		filter(uids), filter([]string{uids[0] + "x"}),
	} {
		countsRequest(t, h, "POST", countsPath, "observer", body, 400)
	}
	countsRequest(t, h, "POST", countsPath, "observer", `{"namespace":"other","uids":["uid-a"]}`, 403)
	if got := countsRequest(t, h, "POST", countsPath, "observer", filter(uids[:200]), 200); got != `{"uids":[],"pairs":[]}` {
		t.Fatalf("empty result: %s", got)
	}
}

func TestMessageCountsSnapshot(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	f.enableKelos(t, server.Registration{})
	ctx := t.Context()
	provision := func(uid, namespace, name, token string) string {
		t.Helper()
		body := fmt.Sprintf(`{"namespace":%q,"name":%q,"token_hash":"%x"}`, namespace, name, sha256.Sum256([]byte(token)))
		return f.request(t, "PUT", sessions+uid, "controller", body, 201)
	}
	provision("uid-a", "team", "a", "alice")
	b := provision("uid-b", "team", "b", "bob")
	d := provision("uid-d", "team", "d", "dan")
	e := provision("uid-e", "other", "b", "eve")
	z := provision("uid-z", "team", "z", "disabled")
	provision("idle", "team", "idle", "idle")
	if _, err := f.store.Create(ctx, agora.Agent{Handle: "uid-c", Kind: "agent", Description: "Kelos Pod c-0"}); err != nil {
		t.Fatal(err)
	}

	alice, bob := f.client(t, "alice"), f.client(t, "bob")
	group := agora.SendRequest{Recipients: []string{b, b, d, e, z, "uid-c"}, Body: "private"}
	m, err := alice.Send(ctx, "group", group)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Send(ctx, "group", group); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"one", "two"} {
		if _, err := alice.Send(ctx, key, agora.SendRequest{Recipients: []string{b}, Body: "private"}); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := bob.Receive(ctx, agora.ReceiveRequest{})
	if err != nil || lease == nil {
		t.Fatalf("receive: %v", err)
	}
	if err := bob.Ack(ctx, lease.ID, lease.Token); err != nil {
		t.Fatal(err)
	}
	if lease, err := bob.Receive(ctx, agora.ReceiveRequest{}); err != nil || lease == nil {
		t.Fatalf("receive: %v", err)
	}

	h, err := server.New(f.store, server.Config{MessageCountsToken: "observer", MessageCountsNamespace: "team"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(body, want string) {
		t.Helper()
		if got := countsRequest(t, h, "POST", countsPath, "observer", body, 200); got != want {
			t.Fatalf("message counts: got %s, want %s", got, want)
		}
	}
	check(`{"namespace":"team","uids":["uid-a","uid-b","uid-c"]}`,
		`{"uids":["uid-a","uid-b"],"pairs":[{"sender":"uid-a","recipient":"uid-b","count":3}]}`)
	for _, client := range []*agora.Client{bob, f.client(t, "eve")} {
		if _, err := client.Send(ctx, "reply", agora.SendRequest{ReplyTo: m.ID, Body: "reply"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.Disable(ctx, z); err != nil {
		t.Fatal(err)
	}
	check(`{"namespace":"team","uids":["uid-b","uid-a","uid-e","uid-z","idle","uid-d"]}`,
		`{"uids":["idle","uid-a","uid-b","uid-d"],"pairs":[{"sender":"uid-a","recipient":"uid-b","count":3},{"sender":"uid-a","recipient":"uid-d","count":1},{"sender":"uid-b","recipient":"uid-a","count":1},{"sender":"uid-b","recipient":"uid-d","count":1}]}`)
	f.request(t, "DELETE", sessions+"uid-b", "controller", "", 204)
	provision("replacement", "team", "b", "fresh")
	check(`{"namespace":"team","uids":["uid-a","uid-b","replacement"]}`,
		`{"uids":["replacement","uid-a"],"pairs":[]}`)
}
