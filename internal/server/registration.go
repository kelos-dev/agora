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

func (reg Registration) install(mux *http.ServeMux, store *mailbox.Store, provisioningToken string) error {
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

	provisioningHash := sha256.Sum256([]byte(provisioningToken))
	register := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if provisioningToken != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+provisioningToken)) == 1 {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		if reg.Mode == "token" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+reg.EnrollmentToken)) != 1 {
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
		if err != nil || len(hash) != sha256.Size || len(req.Description) > 256 ||
			(provisioningToken != "" && subtle.ConstantTimeCompare(hash, provisioningHash[:]) == 1) {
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
