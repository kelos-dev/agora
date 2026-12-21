package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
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
	config := agoracli.MailboxConfig{Server: os.Getenv("AGORA_URL")}
	var handler agoracli.DeliveryHandler
	var err error
	if args[0] == "mcp" || args[0] == "listen" {
		handler, err = parseDeliveryFlags(args, &config)
		if err != nil {
			return err
		}
		if args[0] == "mcp" {
			if config.StateDir == "" {
				dir, err := os.UserConfigDir()
				if err != nil {
					return fmt.Errorf("set --state-dir for Agora credentials: %w", err)
				}
				config.StateDir = filepath.Join(dir, "agora")
			}
			return agoracli.RunMCP(ctx, agoracli.MCPConfig{
				MailboxConfig: config, Handler: handler, Stderr: os.Stderr,
			}, hc, &mcp.StdioTransport{})
		}
		if config.Description != "" && config.StateDir == "" {
			return errors.New("listen --description requires --state-dir")
		}
	}
	var client *agora.Client
	if config.StateDir != "" {
		client, err = config.Client(ctx, hc)
	} else {
		client, err = agora.NewClient(config.Server, os.Getenv("AGORA_TOKEN"), hc)
	}
	if err != nil {
		return err
	}
	cli := agoracli.CLI{Client: client, In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
	if args[0] == "listen" {
		return config.Listen(ctx, cli, handler)
	}
	return cli.Run(ctx, args)
}

func parseDeliveryFlags(args []string, config *agoracli.MailboxConfig) (agoracli.DeliveryHandler, error) {
	fs := flag.NewFlagSet("agora "+args[0], flag.ContinueOnError)
	var server, mode, program string
	fs.StringVar(&server, "server", "", "Agora base URL (defaults to AGORA_URL)")
	fs.StringVar(&config.StateDir, "state-dir", "", "private directory for a self-registered mailbox")
	fs.StringVar(&config.Description, "description", "", "public directory description on registration")
	fs.StringVar(&mode, "on-message", "", "deliver incoming mail to a Kelos Session (kelos)")
	execFlag := "on-message-exec"
	// The MCP transport owns stdout. Only the standalone command
	// forwards program output.
	var stdout io.Writer
	if args[0] == "listen" {
		execFlag = "exec"
		stdout = os.Stdout
	}
	fs.StringVar(&program, execFlag, "", "local program that durably accepts each delivery")
	if err := fs.Parse(args[1:]); err != nil {
		return nil, err
	}
	if fs.NArg() != 0 {
		return nil, errors.New(agoracli.Usage)
	}
	if server != "" {
		config.Server = server
	}
	config.EnrollmentToken = os.Getenv("AGORA_ENROLLMENT_TOKEN")
	switch {
	case mode != "" && program != "":
		return nil, fmt.Errorf("choose only one of --on-message and --%s", execFlag)
	case mode == "kelos":
		socket := os.Getenv("KELOS_SESSION_SOCKET")
		if socket == "" {
			socket = "/tmp/kelos-session/runtime.sock"
		}
		return agoracli.NewKelosHandler(socket)
	case mode != "":
		return nil, fmt.Errorf("unknown --on-message handler %q", mode)
	case program != "":
		return agoracli.NewExecHandler(program, os.Environ(), stdout, os.Stderr)
	case args[0] == "listen":
		return nil, errors.New("listen requires --exec PROGRAM or --on-message kelos")
	}
	return nil, nil
}
