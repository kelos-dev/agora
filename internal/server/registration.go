package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/kelos-dev/agora/internal/mailbox"
)

// Registration controls creation of new agent mailboxes independently of mailbox access.
type Registration struct {
	Mode            string
	EnrollmentToken string
}

func matchesBearer(r *http.Request, token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}

func (c Config) reservedMailboxHash(hash []byte) bool {
	for _, token := range []string{c.KelosProvisioningToken, c.MessageCountsToken} {
		sum := sha256.Sum256([]byte(token))
		if token != "" && subtle.ConstantTimeCompare(hash, sum[:]) == 1 {
			return true
		}
	}
	return false
}

func (c Config) installRegistration(mux *http.ServeMux, store *mailbox.Store) error {
	reg := c.Registration
	switch reg.Mode {
	case "", "disabled":
		if reg.EnrollmentToken != "" {
			return errors.New("AGORA_ENROLLMENT_TOKEN requires AGORA_REGISTRATION=token")
		}
		return nil
	case "open":
		if reg.EnrollmentToken != "" {
			return errors.New("open registration cannot use AGORA_ENROLLMENT_TOKEN")
		}
	case "token":
		if reg.EnrollmentToken == "" || strings.ContainsAny(reg.EnrollmentToken, " \t\r\n") {
			return errors.New("token registration requires a valid AGORA_ENROLLMENT_TOKEN")
		}
	default:
		return errors.New("AGORA_REGISTRATION must be disabled, open or token")
	}

	register := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if matchesBearer(r, c.KelosProvisioningToken) || matchesBearer(r, c.MessageCountsToken) {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		if reg.Mode == "token" && !matchesBearer(r, reg.EnrollmentToken) {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		var req struct {
			TokenHash   string `json:"token_hash"`
			Description string `json:"description"`
		}
		if err := decode(w, r, &req); err != nil {
			fail(w, r, err)
			return
		}
		hash, err := hex.DecodeString(req.TokenHash)
		if err != nil || len(hash) != sha256.Size || len(req.Description) > 256 || c.reservedMailboxHash(hash) {
			fail(w, r, mailbox.ErrInvalid)
			return
		}
		handle, created, err := store.Register(r.Context(), [sha256.Size]byte(hash), req.Description)
		if err != nil {
			fail(w, r, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
			slog.Info("Registered agent", "handle", handle)
		}
		respond(w, status, map[string]string{"handle": handle})
	})
	mux.Handle("POST /v1/register", http.NewCrossOriginProtection().Handler(register))
	return nil
}
