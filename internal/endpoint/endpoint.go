// Package endpoint scopes authenticated requests to one Agora server.
package endpoint

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

func New(base string, client *http.Client) (string, *http.Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", nil, errors.New("an HTTP or HTTPS Agora URL is required")
	}
	if client == nil {
		return "", nil, errors.New("an HTTP client is required")
	}
	hc := *client
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return strings.TrimRight(base, "/"), &hc, nil
}
