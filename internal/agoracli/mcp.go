package agoracli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/kelos-dev/agora/internal/endpoint"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type MCPConfig struct {
	Server          string
	StateDir        string
	Description     string
	EnrollmentToken string
}

// RunMCP exposes the remote server's tools over a local MCP transport.
func RunMCP(ctx context.Context, config MCPConfig, client *http.Client, local mcp.Transport) error {
	base, hc, err := endpoint.New(config.Server, client)
	if err != nil {
		return err
	}
	if local == nil || config.StateDir == "" {
		return errors.New("an MCP transport and a private state directory are required")
	}
	if len(config.Description) > 256 {
		return errors.New("description exceeds 256 bytes")
	}
	if strings.ContainsAny(config.EnrollmentToken, " \t\r\n") {
		return errors.New("invalid AGORA_ENROLLMENT_TOKEN")
	}
	token, err := mailboxToken(ctx, base, config, hc)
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
	return srv.Run(ctx, local)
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
