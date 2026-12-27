package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/mailbox"
)

const dnsLabel = `[a-z0-9](?:[-a-z0-9]*[a-z0-9])?`

var (
	sessionUID    = regexp.MustCompile(`^[a-zA-Z0-9][-a-zA-Z0-9]{0,127}$`)
	namespaceName = regexp.MustCompile("^" + dnsLabel + "$")
	sessionName   = regexp.MustCompile("^" + dnsLabel + `(?:\.` + dnsLabel + ")*$")
)

func (c Config) installKelos(mux *http.ServeMux, store *mailbox.Store) error {
	token := c.KelosProvisioningToken
	if token == "" {
		return nil
	}
	if strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 || token == c.Registration.EnrollmentToken {
		return errors.New("AGORA_KELOS_PROVISIONING_TOKEN requires a separate printable bearer token")
	}
	if _, err := store.Authenticate(context.Background(), token); err == nil {
		return errors.New("AGORA_KELOS_PROVISIONING_TOKEN cannot be a mailbox token")
	} else if !errors.Is(err, mailbox.ErrUnauthorized) {
		return err
	}

	provisioningHash := sha256.Sum256([]byte(token))
	enrollmentHash := sha256.Sum256([]byte(c.Registration.EnrollmentToken))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		uid := r.PathValue("uid")
		if !sessionUID.MatchString(uid) {
			fail(w, r, mailbox.ErrInvalid)
			return
		}
		if r.Method == http.MethodDelete {
			if err := store.RetireSession(r.Context(), uid); err != nil {
				fail(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var req struct {
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
			TokenHash string `json:"token_hash"`
		}
		if err := decode(w, r, &req); err != nil {
			fail(w, r, err)
			return
		}
		if len(req.Namespace) > 63 || !namespaceName.MatchString(req.Namespace) ||
			len(req.Name) > 253 || !sessionName.MatchString(req.Name) {
			fail(w, r, mailbox.ErrInvalid)
			return
		}
		hash, err := hex.DecodeString(req.TokenHash)
		if err != nil || len(hash) != sha256.Size || strings.ToLower(req.TokenHash) != req.TokenHash ||
			subtle.ConstantTimeCompare(hash, provisioningHash[:]) == 1 || subtle.ConstantTimeCompare(hash, enrollmentHash[:]) == 1 {
			fail(w, r, mailbox.ErrInvalid)
			return
		}
		session := agora.KelosSession{UID: uid, Namespace: req.Namespace, Name: req.Name}
		handle, created, err := store.ProvisionSession(r.Context(), session, [sha256.Size]byte(hash))
		if err != nil {
			fail(w, r, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		respond(w, status, map[string]string{"handle": handle})
	})
	protected := http.NewCrossOriginProtection().Handler(handler)
	mux.Handle("PUT /v1/kelos/sessions/{uid}", protected)
	mux.Handle("DELETE /v1/kelos/sessions/{uid}", protected)
	return nil
}
