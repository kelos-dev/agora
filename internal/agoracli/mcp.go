package agoracli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"github.com/kelos-dev/agora"
	"github.com/kelos-dev/agora/internal/endpoint"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type MCPConfig struct {
	MailboxConfig
	Handler DeliveryHandler
	Stderr  io.Writer
}

// RunMCP exposes remote tools and optionally delivers mail
// for the lifetime of the initialized local MCP connection.
func RunMCP(ctx context.Context, config MCPConfig, client *http.Client, local mcp.Transport) error {
	base, hc, err := endpoint.New(config.Server, client)
	if err != nil {
		return err
	}
	if local == nil {
		return errors.New("an MCP transport is required")
	}
	if config.Handler != nil && config.Stderr == nil {
		return errors.New("delivery requires a diagnostic writer")
	}
	token, err := mailboxToken(ctx, base, config.MailboxConfig, hc)
	if err != nil {
		return err
	}
	hc.Transport = bearerTransport{base: hc.Transport, token: token}
	impl := &mcp.Implementation{Name: "agora", Version: "0.1.0"}
	remote, err := mcp.NewClient(impl, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: base + "/mcp", HTTPClient: hc, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("connecting to Agora MCP: %w", err)
	}
	defer remote.Close()
	srv := mcp.NewServer(impl, &mcp.ServerOptions{Instructions: remote.InitializeResult().Instructions})
	for tool, err := range remote.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("listing Agora tools: %w", err)
		}
		srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return remote.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: req.Params.Arguments})
		})
	}
	if config.Handler == nil {
		return srv.Run(ctx, local)
	}
	mailbox, err := agora.NewClient(base, token, client)
	if err != nil {
		return err
	}
	cli := CLI{Client: mailbox, Err: config.Stderr}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var listener sync.WaitGroup
	var listenerErr error
	start := sync.OnceFunc(func() {
		listener.Go(func() {
			listenerErr = config.Listen(ctx, cli, config.Handler)
			cancel()
		})
	})
	// Stateless MCP hosts can discover or call tools without sending
	// notifications/initialized. Start once, using the bridge lifetime.
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err == nil {
				switch method {
				case "notifications/initialized", "server/discover", "tools/list", "tools/call":
					start()
				}
			}
			return result, err
		}
	})
	err = srv.Run(ctx, local)
	cancel()
	listener.Wait()
	if listenerErr != nil && !errors.Is(listenerErr, context.Canceled) {
		return fmt.Errorf("mailbox listener: %w", listenerErr)
	}
	return err
}

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	if b.base == nil {
		b.base = http.DefaultTransport
	}
	return b.base.RoundTrip(r)
}
