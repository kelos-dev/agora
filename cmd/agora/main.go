package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/agoracli"
)

func main() {
	if len(os.Args) == 1 || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Println(agoracli.Usage)
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	client, err := agora.NewClient(os.Getenv("AGORA_URL"), os.Getenv("AGORA_TOKEN"), &http.Client{Timeout: 45 * time.Second})
	if err == nil {
		cli := agoracli.CLI{Client: client, In: os.Stdin, Out: os.Stdout, Err: os.Stderr, ProgramEnv: os.Environ()}
		err = cli.Run(ctx, os.Args[1:])
	}
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
