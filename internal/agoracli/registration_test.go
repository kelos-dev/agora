package agoracli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kelos-dev/agora/internal/mailbox"
	"github.com/kelos-dev/agora/internal/server"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMailboxTokenConcurrentFirstUse(t *testing.T) {
	store, err := mailbox.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app, err := server.New(store, server.Config{Registration: server.Registration{Mode: "open"}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app)
	defer srv.Close()
	cfg := MailboxConfig{StateDir: filepath.Join(t.TempDir(), "state")}
	var wg sync.WaitGroup
	tokens := make([]string, 8)
	for i := range tokens {
		wg.Go(func() {
			token, err := mailboxToken(t.Context(), srv.URL, cfg, srv.Client())
			if err != nil {
				t.Error(err)
			}
			tokens[i] = token
		})
	}
	wg.Wait()
	for _, token := range tokens {
		if token == "" || token != tokens[0] {
			t.Fatal("concurrent launches used different credentials")
		}
	}
	list, err := store.Agents(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("got %d mailboxes: %v", len(list), err)
	}
	if _, err := store.Authenticate(t.Context(), tokens[0]); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(cfg.StateDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("state directory: %v, %v", files, err)
	}
	file := filepath.Join(cfg.StateDir, files[0].Name())
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var saved credential
	if err := json.Unmarshal(data, &saved); err != nil || saved.Handle != list[0].Handle || saved.Token != tokens[0] {
		t.Fatal("credential does not match the registered mailbox")
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("credential permissions: %v, %v", info, err)
	}
	for _, mode := range []os.FileMode{0644, 0600} {
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		if mode == 0600 {
			if err := os.WriteFile(file, []byte("broken"), mode); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := mailboxToken(t.Context(), srv.URL, cfg, srv.Client()); err == nil {
			t.Errorf("accepted invalid credentials with file mode %o", mode)
		}
	}
}

func TestRegistrationRetryAndServerIsolation(t *testing.T) {
	requests := make(chan string, 4)
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Hash string `json:"token_hash"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Hash) != 64 {
			t.Error("missing registration hash")
		}
		requests <- body.Hash
		if count.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"handle":"agent-example"}`))
	}))
	defer srv.Close()
	cfg := MailboxConfig{StateDir: t.TempDir()}
	if _, err := mailboxToken(t.Context(), srv.URL, cfg, srv.Client()); err == nil {
		t.Fatal("failed registration reported success")
	}
	first, err := mailboxToken(t.Context(), srv.URL, cfg, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if <-requests != <-requests {
		t.Fatal("retry changed the credential")
	}
	second, err := mailboxToken(t.Context(), srv.URL+"/other", cfg, srv.Client())
	if err != nil || first == second {
		t.Fatalf("expected a separate credential per server base URL: %v", err)
	}
}

func TestMissingRegistrationHandle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	cfg := MailboxConfig{StateDir: t.TempDir()}
	if _, err := mailboxToken(t.Context(), srv.URL, cfg, srv.Client()); err == nil {
		t.Fatal("accepted registration without a mailbox handle")
	}
}

func TestMCPRejectsRegistrationRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/register" {
			t.Error("forwarded enrollment credentials on redirect")
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	cfg := MailboxConfig{StateDir: t.TempDir(), Server: srv.URL, EnrollmentToken: "private"}
	err := RunMCP(t.Context(), MCPConfig{MailboxConfig: cfg}, srv.Client(), &mcp.StdioTransport{})
	if err == nil || !strings.Contains(err.Error(), "307") || strings.Contains(err.Error(), "private") {
		t.Fatalf("registration error: %v", err)
	}
}
