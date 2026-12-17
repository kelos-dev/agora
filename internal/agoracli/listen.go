package agoracli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strings"
	"time"

	"github.com/kelos-dev/agora"
)

func (c CLI) listen(ctx context.Context, program string) error {
	if program == "" {
		return errors.New("listen requires --exec PROGRAM")
	}
	path, err := exec.LookPath(program)
	if err != nil {
		return err
	}
	for {
		var lease *agora.Lease
		err := c.retry(ctx, func() error {
			var err error
			lease, err = c.Client.Receive(ctx, agora.ReceiveRequest{WaitSeconds: 30})
			return err
		})
		if err != nil {
			return err
		}
		if lease == nil {
			continue
		}
		if err := c.submit(ctx, path, lease.Delivery); err != nil {
			return fmt.Errorf("delivery %s was not acknowledged: %w", lease.ID, err)
		}
		if err := c.retry(ctx, func() error { return c.Client.Ack(ctx, lease.ID, lease.Token) }); err != nil {
			return fmt.Errorf("delivery %s acknowledgement failed: %w", lease.ID, err)
		}
	}
}

func (c CLI) submit(ctx context.Context, path string, d agora.Delivery) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path)
	cmd.Env = make([]string, 0, len(c.ProgramEnv))
	for _, pair := range c.ProgramEnv {
		if !strings.HasPrefix(pair, "AGORA_TOKEN=") && !strings.HasPrefix(pair, "AGORA_ENROLLMENT_TOKEN=") {
			cmd.Env = append(cmd.Env, pair)
		}
	}
	cmd.Stdin = bytes.NewReader(append(data, '\n'))
	cmd.Stdout = c.Out
	cmd.Stderr = c.Err
	return cmd.Run()
}

func (c CLI) retry(ctx context.Context, call func() error) error {
	for backoff := time.Second; ; backoff = min(backoff*2, 30*time.Second) {
		err := call()
		if err == nil || ctx.Err() != nil {
			return err
		}
		var api *agora.APIError
		if errors.As(err, &api) && api.Status < 500 && api.Status != 429 && api.Status != 408 {
			return err
		}
		delay := backoff/2 + rand.N(backoff/2)
		fmt.Fprintf(c.Err, "Mailbox unavailable, retrying in %v: %v\n", delay.Round(time.Millisecond), err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
