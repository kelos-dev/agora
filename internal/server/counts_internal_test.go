package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kelos-dev/agora/internal/mailbox"
)

func TestMessageCountsQueryLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := Config{MessageCountsToken: "observer", MessageCountsNamespace: "team"}
		handler := cfg.messageCountsHandler(func(ctx context.Context, _ string, _ []string) (mailbox.MessageCounts, error) {
			<-ctx.Done()
			return mailbox.MessageCounts{}, ctx.Err()
		})
		request := func() *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "/v1/kelos/message-counts", strings.NewReader(`{"namespace":"team","uids":["uid-a"]}`))
			r.Header.Set("Authorization", "Bearer observer")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w
		}
		start := time.Now()
		first := make(chan *httptest.ResponseRecorder, 1)
		go func() { first <- request() }()
		synctest.Wait()
		if w := request(); w.Code != 503 || !strings.Contains(w.Body.String(), "busy") || time.Since(start) != 0 {
			t.Fatalf("overlapping query returned %d: %s", w.Code, w.Body)
		}
		if w := <-first; w.Code != 503 || !strings.Contains(w.Body.String(), "timed out") || time.Since(start) != 5*time.Second {
			t.Fatalf("expired query returned %d: %s", w.Code, w.Body)
		}
	})
}
