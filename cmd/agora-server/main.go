package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/mailbox"
	"github.com/kelos-dev/agora/internal/server"
)

func main() {
	path := os.Getenv("AGORA_DATA")
	if path == "" {
		path = "agora.db"
	}
	addr := os.Getenv("AGORA_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	config := server.Config{
		Registration: server.Registration{
			Mode:            os.Getenv("AGORA_REGISTRATION"),
			EnrollmentToken: os.Getenv("AGORA_ENROLLMENT_TOKEN"),
		},
		KelosProvisioningToken: os.Getenv("AGORA_KELOS_PROVISIONING_TOKEN"),
		MessageCountsToken:     os.Getenv("AGORA_MESSAGE_COUNTS_TOKEN"),
		MessageCountsNamespace: os.Getenv("AGORA_MESSAGE_COUNTS_NAMESPACE"),
	}
	if err := run(path, addr, config, os.Args[1:]); err != nil {
		slog.Error("Agora failed", "error", err)
		os.Exit(1)
	}
}

func run(path, addr string, config server.Config, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := mailbox.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	if len(args) > 0 {
		return administer(ctx, store, args)
	}

	app, err := server.New(store, config)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	slog.Info("Starting Agora server", "addr", addr, "data", path)
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

func administer(ctx context.Context, store *mailbox.Store, args []string) error {
	fs := flag.NewFlagSet("agora-server "+args[0], flag.ContinueOnError)
	a := agora.Agent{}
	if args[0] == "create" {
		fs.StringVar(&a.Kind, "kind", "agent", "agent or human")
		fs.StringVar(&a.Description, "description", "", "directory description")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: agora-server create|rotate|disable [flags] HANDLE")
	}
	a.Handle = fs.Arg(0)
	var token string
	var err error
	switch args[0] {
	case "create":
		token, err = store.Create(ctx, a)
	case "rotate":
		token, err = store.Rotate(ctx, a.Handle)
	case "disable":
		return store.Disable(ctx, a.Handle)
	default:
		return errors.New("unknown administration command")
	}
	if err != nil {
		return err
	}
	_, err = fmt.Println(token)
	return err
}
