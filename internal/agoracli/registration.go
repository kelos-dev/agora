package agoracli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
)

type credential struct {
	Token  string `json:"token"`
	Handle string `json:"handle,omitempty"`
}

func mailboxToken(ctx context.Context, base string, config MCPConfig, client *http.Client) (string, error) {
	if err := os.MkdirAll(config.StateDir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(config.StateDir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(base))))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// Persist before registration so a lost response retries the same mailbox.
		var secret [32]byte
		rand.Read(secret[:])
		err = saveCredential(path, credential{Token: hex.EncodeToString(secret[:])})
		if err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", fmt.Errorf("expected a private credential file (0600) at %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var cred credential
	if err := json.Unmarshal(data, &cred); err != nil || len(cred.Token) != 64 {
		return "", fmt.Errorf("invalid Agora credential in %s", path)
	}
	if _, err := hex.DecodeString(cred.Token); err != nil {
		return "", fmt.Errorf("invalid Agora credential in %s", path)
	}
	if cred.Handle == "" {
		cred.Handle, err = register(ctx, base, config, client, cred.Token)
		if err != nil {
			return "", err
		}
		slog.Info("Registered Agora mailbox", "handle", cred.Handle)
		if err := saveCredential(path, cred); err != nil {
			return "", err
		}
	}
	return cred.Token, nil
}

func saveCredential(path string, cred credential) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".credential-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(cred)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if cred.Handle == "" {
		// Concurrent MCP clients must all use the first complete credential.
		return os.Link(f.Name(), path)
	}
	return os.Rename(f.Name(), path)
}

func register(ctx context.Context, base string, config MCPConfig, client *http.Client, token string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"token_hash": fmt.Sprintf("%x", sha256.Sum256([]byte(token))), "description": config.Description,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/register", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if config.EnrollmentToken != "" {
		req.Header.Set("Authorization", "Bearer "+config.EnrollmentToken)
	}
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("registering Agora mailbox: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		var result struct {
			Handle string `json:"handle"`
		}
		if err := json.NewDecoder(res.Body).Decode(&result); err != nil || result.Handle == "" {
			return "", errors.New("Agora registration returned no mailbox handle")
		}
		return result.Handle, nil
	}
	switch res.StatusCode {
	case http.StatusNotFound:
		return "", errors.New("Agora self-registration is unavailable, check --server and AGORA_REGISTRATION")
	case http.StatusUnauthorized:
		return "", errors.New("Agora registration denied, check AGORA_ENROLLMENT_TOKEN or mailbox revocation")
	default:
		return "", fmt.Errorf("registering Agora mailbox: HTTP %d", res.StatusCode)
	}
}
