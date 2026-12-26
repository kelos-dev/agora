package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/agoracli"
	"github.com/kelos-dev/agora/internal/server"
)

const sessions = "/v1/kelos/sessions/"

func (f *fixture) enableKelos(t *testing.T, registration server.Registration) {
	t.Helper()
	h, err := server.New(f.store, server.Config{Registration: registration, KelosProvisioningToken: "controller"})
	if err != nil {
		t.Fatal(err)
	}
	f.http.Close()
	f.http = httptest.NewServer(h)
}

func sessionBody(token string) string {
	return fmt.Sprintf(`{"namespace":"team","name":"worker.1","token_hash":"%x"}`, sha256.Sum256([]byte(token)))
}

func (f *fixture) request(t *testing.T, method, path, token, body string, want int) string {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.http.Config.Handler.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
	}
	if want == 200 || want == 201 {
		var result map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result) != 1 || !strings.HasPrefix(result["handle"], "agent-") {
			t.Fatalf("expected only a handle, got %s", w.Body)
		}
		return result["handle"]
	}
	return ""
}

func TestKelosAuthority(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	const path = sessions + "uid"
	body := sessionBody("worker")
	f.request(t, "PUT", path, "controller", body, 404)
	f.request(t, "DELETE", path, "controller", "", 404)
	enrollment := server.Registration{Mode: "token", EnrollmentToken: "join"}
	manual := f.provision(t, "manual")
	for _, token := range []string{"bad token", "join", manual} {
		if _, err := server.New(f.store, server.Config{Registration: enrollment, KelosProvisioningToken: token}); err == nil {
			t.Fatal("accepted invalid provisioning credential")
		}
	}
	f.enableKelos(t, enrollment)
	for _, token := range []string{"", "join", manual} {
		f.request(t, "PUT", path, token, body, 401)
		f.request(t, "DELETE", path, token, "", 401)
	}
	f.request(t, "GET", "/v1/agents", "controller", "", 401)
	f.request(t, "POST", "/mcp", "controller", "", 401)
	f.request(t, "POST", "/v1/register", "controller", body, 401)
	f.request(t, "PUT", path, "controller", sessionBody(manual), 409)
	for _, bad := range []string{
		sessionBody("controller"), sessionBody("join"), "{}", body + "{}",
		body[:len(body)-1] + `,"handle":"manual"}`, body[:len(body)-1] + `,"uid":"other"}`,
		strings.Replace(body, "team", "a.b", 1), strings.Replace(body, "worker.1", "a..b", 1),
		strings.Replace(body, "worker.1", strings.Repeat("a", 254), 1),
		body[:len(body)-3] + `A"}`,
	} {
		f.request(t, "PUT", path, "controller", bad, 400)
	}
	f.request(t, "DELETE", sessions+"bad%2Fuid", "controller", "", 400)
	f.enableKelos(t, server.Registration{Mode: "open"})
	reg := func(token string) string {
		return fmt.Sprintf(`{"token_hash":"%x","description":"Kelos Pod worker.1-0"}`, sha256.Sum256([]byte(token)))
	}
	f.request(t, "POST", "/v1/register", "controller", reg("copy"), 401)
	f.request(t, "POST", "/v1/register", "", reg("controller"), 400)
	f.request(t, "POST", "/v1/register", "", `{"kelos_session":{},`+reg("copy")[1:], 400)
	f.request(t, "POST", "/v1/register", "", reg("copy"), 201)
	f.request(t, "PUT", path, "controller", sessionBody("copy"), 409)
	f.request(t, "PUT", path, "controller", body, 201)
	f.request(t, "POST", "/v1/register", "", reg("worker"), 401)
	f.request(t, "DELETE", path, "worker", "", 401)
	f.request(t, "DELETE", path, "controller", "", 204)
	f.request(t, "POST", "/v1/register", "", reg("worker"), 401)
	if agents, err := f.client(t, manual).Agents(t.Context()); err != nil || len(agents) != 2 || agents[0].KelosSession != nil || agents[1].KelosSession != nil {
		t.Fatalf("unmanaged directory: %+v, %v", agents, err)
	}
}

func TestKelosLifecycle(t *testing.T) {
	ctx := t.Context()
	db := filepath.Join(t.TempDir(), "mail.db")
	f := start(t, db)
	f.enableKelos(t, server.Registration{})
	const path = sessions + "uid-1"
	body := sessionBody("worker")
	peerToken := f.provision(t, "peer")
	handle := f.request(t, "PUT", path, "controller", body, 201)
	if _, err := f.store.Rotate(ctx, handle); err == nil {
		t.Fatal("rotated a managed credential")
	}
	send := agora.SendRequest{Recipients: []string{handle}, Body: "sample"}
	if _, err := f.client(t, peerToken).Send(ctx, "sample", send); err != nil {
		t.Fatal(err)
	}
	f.close()
	f = start(t, db)
	f.enableKelos(t, server.Registration{})
	if got := f.request(t, "PUT", path, "controller", body, 200); got != handle {
		t.Fatal("handle changed on retry")
	}
	f.request(t, "PUT", path, "controller", sessionBody("replacement"), 409)
	f.request(t, "PUT", path, "controller", strings.Replace(body, "team", "other", 1), 409)
	f.request(t, "PUT", path, "controller", strings.Replace(body, "worker.1", "other", 1), 409)
	f.request(t, "PUT", sessions+"uid-2", "controller", sessionBody("next"), 409)
	worker := f.client(t, "worker")
	if inbox, err := worker.Inbox(ctx, 0, 5); err != nil || len(inbox) != 1 {
		t.Fatalf("inbox after retry: %+v, %v", inbox, err)
	}
	want := agora.KelosSession{Namespace: "team", Name: "worker.1", UID: "uid-1"}
	dir := call[struct{ Agents []agora.Agent }](t, f.connect(t, peerToken), "list_agents", nil)
	agents, err := worker.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range [][]agora.Agent{dir.Agents, agents} {
		if len(got) != 2 || got[0].Handle != handle || got[0].Description != "" || got[0].KelosSession == nil ||
			*got[0].KelosSession != want || got[1].KelosSession != nil {
			t.Fatalf("unexpected directory: %+v", got)
		}
	}
	var out strings.Builder
	cli := agoracli.CLI{Client: worker, In: strings.NewReader(""), Out: &out, Err: io.Discard}
	if err := cli.Run(ctx, []string{"agents"}); err != nil || out.String() != handle+"\tagent\t\"\"\tkelos_session=team/worker.1 uid=uid-1\npeer\tagent\t\"\"\n" {
		t.Fatalf("agents: %q, %v", out.String(), err)
	}
	f.request(t, "DELETE", path, "controller", "", 204)
	if _, err := f.store.Rotate(ctx, handle); err == nil {
		t.Fatal("revived a retired Session")
	}
	_, err = worker.Agents(ctx)
	status(t, err, 401)
	peer := f.client(t, peerToken)
	_, err = peer.Send(ctx, "again", send)
	status(t, err, 400)
	f.request(t, "PUT", sessions+"uid-2", "controller", body, 409)
	next := f.request(t, "PUT", sessions+"uid-2", "controller", sessionBody("next"), 201)
	f.request(t, "DELETE", path, "controller", "", 204)
	f.request(t, "PUT", path, "controller", body, 409)
	f.request(t, "PUT", path, "controller", strings.Replace(sessionBody("fresh"), "team", "other", 1), 409)
	if got, err := peer.Agents(ctx); err != nil || len(got) != 2 || got[0].Handle != next || handle == next {
		t.Fatalf("directory after stale delete: %+v, %v", got, err)
	}
	if got, err := f.client(t, "next").Inbox(ctx, 0, 5); err != nil || len(got) != 0 {
		t.Fatalf("replacement mailbox: %+v, %v", got, err)
	}
}

func TestKelosInterruptedProvisioning(t *testing.T) {
	f := start(t, filepath.Join(t.TempDir(), "mail.db"))
	f.enableKelos(t, server.Registration{})
	const path = sessions + "uid"
	for _, method := range []string{"PUT", "DELETE"} {
		ctx, cancel := context.WithCancel(t.Context())
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(sessionBody("worker")))
		req.Header.Set("Authorization", "Bearer controller")
		cancel()
		w := httptest.NewRecorder()
		f.http.Config.Handler.ServeHTTP(w, req)
		if w.Code != 503 {
			t.Fatalf("interrupted %s: %d", method, w.Code)
		}
	}
	f.request(t, "PUT", path, "controller", sessionBody("worker"), 201)
}
