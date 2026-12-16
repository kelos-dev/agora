package agora

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientConfig(t *testing.T) {
	for _, tc := range []struct {
		base, token string
		client      *http.Client
	}{
		{"", "token", http.DefaultClient},
		{"https://example.com", "", http.DefaultClient},
		{"https://user@example.com", "token", http.DefaultClient},
		{"https://example.com", "token", nil},
	} {
		if _, err := NewClient(tc.base, tc.token, tc.client); err == nil {
			t.Errorf("accepted invalid configuration for %q", tc.base)
		}
	}
}

func TestClientDoesNotForwardCredentialsOnRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/v1/agents" {
			t.Error("followed redirect")
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL+"/prefix/", "token", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Agents(t.Context())
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusTemporaryRedirect {
		t.Fatalf("redirect: %v", err)
	}
}
