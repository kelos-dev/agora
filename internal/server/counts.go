package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kelos-dev/agora/internal/mailbox"
)

func (c Config) installMessageCounts(mux *http.ServeMux, store *mailbox.Store) error {
	token, prefix := c.MessageCountsToken, c.MessageCountsPrefix
	if token == "" && prefix == "" {
		return nil
	}
	if token == "" || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return errors.New("message counts require a valid AGORA_MESSAGE_COUNTS_TOKEN")
	}
	if strings.TrimSpace(prefix) == "" || len(prefix) > 256 || !utf8.ValidString(prefix) {
		return errors.New("message counts require a nonblank AGORA_MESSAGE_COUNTS_PREFIX of at most 256 bytes")
	}
	if token == c.Registration.EnrollmentToken {
		return errors.New("message counts require a separate token from enrollment")
	}
	if _, err := store.Authenticate(context.Background(), token); err == nil {
		return errors.New("message counts cannot use a mailbox token")
	} else if !errors.Is(err, mailbox.ErrUnauthorized) {
		return err
	}

	counts := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		var req struct {
			Descriptions []string `json:"descriptions"`
		}
		if err := decode(w, r, &req); err != nil {
			fail(w, r, err)
			return
		}
		// Bound time on the single mailbox connection even for large histories.
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := store.MessageCounts(ctx, prefix, req.Descriptions)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				slog.Warn("Message counts query timed out", "descriptions", len(req.Descriptions))
				respond(w, http.StatusServiceUnavailable, map[string]string{"error": "message counts query timed out"})
				return
			}
			fail(w, r, err)
			return
		}
		respond(w, http.StatusOK, result)
	})
	mux.Handle("POST /v1/message-counts", http.NewCrossOriginProtection().Handler(counts))
	return nil
}
