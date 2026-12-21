package agoracli

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelos-dev/agora"
)

func TestKelosSendReceipt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		receipt string
		wantOK  bool
	}{
		{"accepted", `{"type":"request.accepted","requestId":"agora:d1"}`, true},
		{"different request", `{"type":"request.accepted","requestId":"other"}`, false},
		{"different event", `{"type":"user.message","requestId":"agora:d1"}`, false},
		{"rejected", `{"type":"error","requestId":"agora:d1","text":"private"}`, false},
		{"disconnected", "", false},
		{"cancelled", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			handler, err := NewKelosHandler(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- handler(ctx, agora.Delivery{ID: "d1", Message: agora.Message{Body: "hello"}})
			}()
			deadline, _ := ctx.Deadline()
			listener.SetDeadline(deadline)
			conn, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(deadline)
			var req kelosRequest
			if err := json.NewDecoder(conn).Decode(&req); err != nil || req.Type != "message.send" || req.RequestID != "agora:d1" || req.Immediate {
				t.Fatalf("submission: %+v, %v", req, err)
			}
			switch tc.name {
			case "disconnected":
				conn.Close()
			case "cancelled":
				cancel()
			default:
				if _, err := conn.Write([]byte(tc.receipt)); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if (err == nil) != tc.wantOK || (err != nil && strings.Contains(err.Error(), "private")) {
					t.Fatalf("acceptance: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("handler did not stop after the receipt or cancellation")
			}
		})
	}
}

func TestKelosPromptPreservesCode(t *testing.T) {
	const code = "if a < b && c > d { return }"
	text, err := kelosPrompt(agora.Message{Body: code})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, code) {
		t.Fatalf("expected literal code in prompt, got %q", text)
	}
}

func TestKelosPromptTruncatesLongBody(t *testing.T) {
	text, err := kelosPrompt(agora.Message{ID: "msg_1", Body: strings.Repeat("界", 1<<16)})
	if err != nil || len(text) > 34*1024 || !strings.Contains(text, "read_message") || !strings.Contains(text, "msg_1") || strings.Contains(text, "�") {
		t.Fatalf("unexpected message preview: %d bytes, error = %v", len(text), err)
	}
}
