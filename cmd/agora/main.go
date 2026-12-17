package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/agoracli"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	if len(os.Args) == 1 || os.Args[1] == "--help" || os.Args[1] == "help" {
		fmt.Println(agoracli.Usage)
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil && ctx.Err() == nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	hc := &http.Client{Timeout: 45 * time.Second}
	base := os.Getenv("AGORA_URL")
	if args[0] == "mcp" {
		var config agoracli.MCPConfig
		fs := flag.NewFlagSet("agora mcp", flag.ContinueOnError)
		fs.StringVar(&config.Server, "server", "", "Agora base URL (defaults to AGORA_URL)")
		fs.StringVar(&config.StateDir, "state-dir", "", "private directory for mailbox credentials")
		fs.StringVar(&config.Description, "description", "", "public directory description on registration")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New(agoracli.Usage)
		}
		if config.Server == "" {
			config.Server = base
		}
		if config.StateDir == "" {
			dir, err := os.UserConfigDir()
			if err != nil {
				return fmt.Errorf("set --state-dir for Agora credentials: %w", err)
			}
			config.StateDir = filepath.Join(dir, "agora")
		}
		config.EnrollmentToken = os.Getenv("AGORA_ENROLLMENT_TOKEN")
		return agoracli.RunMCP(ctx, config, hc, &mcp.StdioTransport{})
	}
	client, err := agora.NewClient(base, os.Getenv("AGORA_TOKEN"), hc)
	if err != nil {
		return err
	}
	cli := agoracli.CLI{Client: client, In: os.Stdin, Out: os.Stdout, Err: os.Stderr, ProgramEnv: os.Environ()}
	return cli.Run(ctx, args)
}
