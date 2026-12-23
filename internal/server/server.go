// Package server exposes Agora's authenticated mailbox API.
package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/mailbox"
)

type server struct{ store *mailbox.Store }

type handler func(http.ResponseWriter, *http.Request, string) error

const maxRequestBytes = 1 << 20

type Config struct {
	Registration           Registration
	KelosProvisioningToken string
	MessageCountsToken     string
	MessageCountsNamespace string
}

func New(store *mailbox.Store, config Config) (http.Handler, error) {
	if store == nil {
		return nil, errors.New("mailbox store is required")
	}
	s := server{store}
	mux := http.NewServeMux()
	if err := config.installKelos(mux, store); err != nil {
		return nil, err
	}
	if err := config.installMessageCounts(mux, store); err != nil {
		return nil, err
	}
	if err := config.installRegistration(mux, store); err != nil {
		return nil, err
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(s.authorize(s.mcpHandler())))
	mux.HandleFunc("GET /v1/agents", s.authorize(s.agents))
	mux.HandleFunc("POST /v1/messages", s.authorize(s.send))
	mux.HandleFunc("GET /v1/messages/{id}", s.authorize(s.read))
	mux.HandleFunc("GET /v1/conversations/{id}/messages", s.authorize(s.history))
	mux.HandleFunc("GET /v1/inbox", s.authorize(s.inbox))
	mux.HandleFunc("POST /v1/deliveries/receive", s.authorize(s.receive))
	mux.HandleFunc("POST /v1/deliveries/{id}/ack", s.authorize(s.ack))
	return mux, nil
}

func (s server) authorize(next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			fail(w, r, mailbox.ErrUnauthorized)
			return
		}
		actor, err := s.store.Authenticate(r.Context(), token)
		if err == nil {
			err = next(w, r, actor)
		}
		if err == nil {
			return
		}
		fail(w, r, err)
	}
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		respond(w, http.StatusServiceUnavailable, map[string]string{"error": "request interrupted"})
		return
	}
	status, err := mailboxError(err)
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	respond(w, status, map[string]string{"error": err.Error()})
}

func mailboxError(err error) (int, error) {
	switch {
	case errors.Is(err, mailbox.ErrUnauthorized):
		return http.StatusUnauthorized, err
	case errors.Is(err, mailbox.ErrInvalid):
		return http.StatusBadRequest, err
	case errors.Is(err, mailbox.ErrNotFound):
		return http.StatusNotFound, err
	case errors.Is(err, mailbox.ErrLease), errors.Is(err, mailbox.ErrConflict), errors.Is(err, mailbox.ErrSessionConflict):
		return http.StatusConflict, err
	default:
		slog.Error("Mailbox operation failed", "error", err)
		return http.StatusInternalServerError, errors.New("mailbox unavailable")
	}
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode[T any](w http.ResponseWriter, r *http.Request, v *T) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&v) != nil || v == nil || decoder.Decode(new(any)) != io.EOF {
		return mailbox.ErrInvalid
	}
	return nil
}

type pageParams struct {
	After int64 `json:"after,omitempty" jsonschema:"Return items after this message sequence. Defaults to 0."`
	Limit *int  `json:"limit,omitempty" jsonschema:"Page size from 1 to 100. Defaults to 50."`
}

func (p pageParams) bounds() (int64, int, error) {
	limit := 50
	if p.Limit != nil {
		limit = *p.Limit
	}
	if p.After < 0 || limit < 1 || limit > 100 {
		return 0, 0, mailbox.ErrInvalid
	}
	return p.After, limit, nil
}

func page(r *http.Request) (int64, int, error) {
	q := r.URL.Query()
	var p pageParams
	var err error
	if q.Has("after") {
		p.After, err = strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil {
			return 0, 0, mailbox.ErrInvalid
		}
	}
	if q.Has("limit") {
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil {
			return 0, 0, mailbox.ErrInvalid
		}
		p.Limit = &limit
	}
	return p.bounds()
}

func (s server) agents(w http.ResponseWriter, r *http.Request, _ string) error {
	agents, err := s.store.Agents(r.Context())
	if err != nil {
		return err
	}
	respond(w, http.StatusOK, agents)
	return nil
}

func (s server) send(w http.ResponseWriter, r *http.Request, actor string) error {
	var req agora.SendRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	m, created, err := s.store.Send(r.Context(), actor, r.Header.Get("Idempotency-Key"), req)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	respond(w, status, m)
	return nil
}

func (s server) read(w http.ResponseWriter, r *http.Request, actor string) error {
	m, err := s.store.Read(r.Context(), actor, r.PathValue("id"))
	if err != nil {
		return err
	}
	respond(w, http.StatusOK, m)
	return nil
}

func (s server) history(w http.ResponseWriter, r *http.Request, actor string) error {
	after, limit, err := page(r)
	if err != nil {
		return err
	}
	messages, err := s.store.History(r.Context(), actor, r.PathValue("id"), after, limit)
	if err != nil {
		return err
	}
	respond(w, http.StatusOK, messages)
	return nil
}

func (s server) inbox(w http.ResponseWriter, r *http.Request, actor string) error {
	after, limit, err := page(r)
	if err != nil {
		return err
	}
	deliveries, err := s.store.Inbox(r.Context(), actor, after, limit)
	if err != nil {
		return err
	}
	respond(w, http.StatusOK, deliveries)
	return nil
}

func (s server) receive(w http.ResponseWriter, r *http.Request, actor string) error {
	var req agora.ReceiveRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	lease, err := s.store.Receive(r.Context(), actor, token, req)
	if err != nil {
		return err
	}
	if lease == nil {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	respond(w, http.StatusOK, lease)
	return nil
}

func (s server) ack(w http.ResponseWriter, r *http.Request, actor string) error {
	var req agora.Acknowledgement
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := s.store.Ack(r.Context(), actor, r.PathValue("id"), req.Token); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
