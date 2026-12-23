package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kelos-dev/agora/internal/mailbox"
)

func validSessionUIDs(uids []string) bool {
	if len(uids) == 0 || len(uids) > 200 {
		return false
	}
	seen := make(map[string]bool, len(uids))
	for _, uid := range uids {
		if !sessionUID.MatchString(uid) || seen[uid] {
			return false
		}
		seen[uid] = true
	}
	return true
}

func (c Config) installMessageCounts(mux *http.ServeMux, store *mailbox.Store) error {
	token, namespace := c.MessageCountsToken, c.MessageCountsNamespace
	if token == "" && namespace == "" {
		return nil
	}
	if token == "" || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 ||
		token == c.Registration.EnrollmentToken || token == c.KelosProvisioningToken {
		return errors.New("AGORA_MESSAGE_COUNTS_TOKEN requires a separate printable bearer token")
	}
	if len(namespace) > 63 || !namespaceName.MatchString(namespace) {
		return errors.New("AGORA_MESSAGE_COUNTS_NAMESPACE requires a namespace DNS label")
	}
	if _, err := store.Authenticate(context.Background(), token); err == nil {
		return errors.New("AGORA_MESSAGE_COUNTS_TOKEN cannot be a mailbox token")
	} else if !errors.Is(err, mailbox.ErrUnauthorized) {
		return err
	}

	counts := c.messageCountsHandler(store.MessageCounts)
	mux.Handle("POST /v1/kelos/message-counts", http.NewCrossOriginProtection().Handler(counts))
	return nil
}

func (c Config) messageCountsHandler(query func(context.Context, string, []string) (mailbox.MessageCounts, error)) http.HandlerFunc {
	var busy sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !matchesBearer(r, c.MessageCountsToken) {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		var req struct {
			Namespace string   `json:"namespace"`
			UIDs      []string `json:"uids"`
		}
		if err := decode(w, r, &req); err != nil || !validSessionUIDs(req.UIDs) ||
			len(req.Namespace) > 63 || !namespaceName.MatchString(req.Namespace) {
			fail(w, r, mailbox.ErrInvalid)
			return
		}
		if req.Namespace != c.MessageCountsNamespace {
			respond(w, http.StatusForbidden, map[string]string{"error": "namespace not permitted"})
			return
		}
		// Keep expensive queries from queuing on the single mailbox connection.
		if !busy.TryLock() {
			respond(w, http.StatusServiceUnavailable, map[string]string{"error": "message counts busy"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := query(ctx, c.MessageCountsNamespace, req.UIDs)
		busy.Unlock()
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				slog.Warn("Message counts query timed out", "uid_count", len(req.UIDs))
				respond(w, http.StatusServiceUnavailable, map[string]string{"error": "message counts query timed out"})
				return
			}
			fail(w, r, err)
			return
		}
		respond(w, http.StatusOK, result)
	}
}
