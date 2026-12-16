package agora

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Client addresses one authenticated mailbox.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient accepts an origin or proxy base path. Allow more than 30 seconds
// for the HTTP timeout when using long polls.
func NewClient(base, token string, httpClient *http.Client) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("an HTTP or HTTPS Agora URL is required")
	}
	if token == "" || strings.ContainsAny(token, " \r\n\t") || httpClient == nil {
		return nil, errors.New("a token and HTTP client are required")
	}
	// Credentials and lease bodies are scoped to this server.
	hc := *httpClient
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(base, "/") + "/v1", token: token, http: &hc}, nil
}

// APIError describes a non-success response.
type APIError struct {
	Status  int    `json:"-"`
	Message string `json:"error"`
}

func (e *APIError) Error() string { return fmt.Sprintf("agora: HTTP %d: %s", e.Status, e.Message) }

func (c *Client) request(ctx context.Context, path, key string, in, out any) error {
	method := http.MethodGet
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		method = http.MethodPost
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		failure := &APIError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		_ = json.NewDecoder(resp.Body).Decode(failure)
		return failure
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) Agents(ctx context.Context) ([]Agent, error) {
	var a []Agent
	err := c.request(ctx, "/agents", "", nil, &a)
	return a, err
}

// Send requires a key unique to the logical send. Reuse it on retry.
func (c *Client) Send(ctx context.Context, key string, req SendRequest) (Message, error) {
	var m Message
	err := c.request(ctx, "/messages", key, req, &m)
	return m, err
}

func (c *Client) Read(ctx context.Context, id string) (Message, error) {
	var m Message
	err := c.request(ctx, "/messages/"+url.PathEscape(id), "", nil, &m)
	return m, err
}

// Inbox returns outstanding deliveries after the given server sequence without claiming them.
func (c *Client) Inbox(ctx context.Context, after int64, limit int) ([]Delivery, error) {
	var ds []Delivery
	err := c.request(ctx, fmt.Sprintf("/inbox?after=%d&limit=%d", after, limit), "", nil, &ds)
	return ds, err
}

func (c *Client) History(ctx context.Context, conversation string, after int64, limit int) ([]Message, error) {
	var ms []Message
	err := c.request(ctx, fmt.Sprintf("/conversations/%s/messages?after=%d&limit=%d", url.PathEscape(conversation), after, limit), "", nil, &ms)
	return ms, err
}

// Receive leases one delivery, returning nil on timeout.
func (c *Client) Receive(ctx context.Context, req ReceiveRequest) (*Lease, error) {
	var lease *Lease
	err := c.request(ctx, "/deliveries/receive", "", req, &lease)
	return lease, err
}

// Ack confirms durable acceptance by the receiver. Retrying the same lease is safe.
func (c *Client) Ack(ctx context.Context, id, token string) error {
	return c.request(ctx, "/deliveries/"+url.PathEscape(id)+"/ack", "", Acknowledgement{Token: token}, nil)
}
