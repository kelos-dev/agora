package agoracli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/agora"
)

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
test -z "${AGORA_TOKEN+x}" && test -z "${AGORA_ENROLLMENT_TOKEN+x}" && test "$QUEUE" = inbox || exit 2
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
					io.WriteString(w, `{"delivery_id":"d1","lease_token":"secret","message":{"body":"$(whoami)"}}`)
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
			cli.ProgramEnv = []string{"AGORA_TOKEN=token", "AGORA_ENROLLMENT_TOKEN=secret", "QUEUE=inbox"}
			err = cli.Run(ctx, []string{"listen", "--exec", path})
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
