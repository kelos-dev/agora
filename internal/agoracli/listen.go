package agoracli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"time"

	"github.com/kelos-dev/agora"
)

// A DeliveryHandler returns nil once it accepts responsibility for a delivery.
type DeliveryHandler func(context.Context, agora.Delivery) error

// Listen delivers one message at a time. Clients sharing a registered mailbox
// elect one listener and resume the oldest outstanding delivery on handoff.
func (config MailboxConfig) Listen(ctx context.Context, cli CLI, handler DeliveryHandler) error {
	if handler == nil {
		return errors.New("a delivery handler is required")
	}
	if config.StateDir == "" {
		return cli.listen(ctx, handler, "")
	}
	path := mailboxPath(config.StateDir, config.Server)
	lock, err := lockListener(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	return cli.listen(ctx, handler, path+".accepted")
}

func (c CLI) listen(ctx context.Context, handler DeliveryHandler, checkpoint string) error {
	logger := slog.New(slog.NewTextHandler(c.Err, nil))
	receiveLog := logger.With("operation", "receive")
	registered := checkpoint != ""
	var accepted string
	if registered {
		data, err := os.ReadFile(checkpoint)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		accepted = string(data)
	}
	for {
		var lease *agora.Lease
		err := retry(ctx, receiveLog, func() error {
			var err error
			lease, err = c.receive(ctx, registered)
			return err
		})
		if err != nil {
			return err
		}
		if lease == nil {
			continue
		}
		if lease.LeaseExpiresAt == nil || lease.ID == "" || lease.Token == "" {
			return errors.New("incomplete Agora lease")
		}
		deliveryLog := logger.With("delivery_id", lease.ID)
		if lease.ID != accepted {
			if err := deliverWithinLease(ctx, handler, lease.Delivery); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !registered {
					return fmt.Errorf("delivery %s was not acknowledged: %w", lease.ID, err)
				}
				deliveryLog.Warn("Delivery failed, retrying after lease expiry", "operation", "deliver", "error", err)
				continue
			}
			if registered {
				// A replacement listener may need to acknowledge the same
				// delivery under a fresh lease. Only one can be in flight.
				accepted = lease.ID
				if err := os.WriteFile(checkpoint, []byte(accepted), 0600); err != nil {
					deliveryLog.Warn("Could not save delivery receipt", "operation", "deliver", "error", err)
				}
			}
		}
		ackLog := deliveryLog.With("operation", "ack")
		if err := retry(ctx, ackLog, func() error { return c.Client.Ack(ctx, lease.ID, lease.Token) }); err != nil {
			var api *agora.APIError
			if registered && errors.As(err, &api) && api.Status == http.StatusConflict {
				ackLog.Warn("Agora rejected the lease acknowledgement, retrying")
				continue
			}
			return fmt.Errorf("delivery %s acknowledgement failed: %w", lease.ID, err)
		}
	}
}

func (c CLI) receive(ctx context.Context, ordered bool) (*agora.Lease, error) {
	req := agora.ReceiveRequest{WaitSeconds: 30}
	if ordered {
		// An untargeted receive skips outstanding leases and can
		// deliver a later message before a failed attempt is retried.
		pending, err := c.Client.Inbox(ctx, 0, 1)
		if err != nil {
			return nil, err
		}
		if len(pending) > 0 {
			req.DeliveryID = pending[0].ID
		}
	}
	return c.Client.Receive(ctx, req)
}

func deliverWithinLease(ctx context.Context, handler DeliveryHandler, delivery agora.Delivery) error {
	ctx, cancel := context.WithDeadline(ctx, *delivery.LeaseExpiresAt)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return handler(ctx, delivery)
}

func retry(ctx context.Context, logger *slog.Logger, call func() error) error {
	for backoff := time.Second; ; backoff = min(backoff*2, 30*time.Second) {
		err := call()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var api *agora.APIError
		if errors.As(err, &api) && api.Status < 500 && api.Status != 429 && api.Status != 408 {
			return err
		}
		delay := backoff/2 + rand.N(backoff/2)
		logger.Warn("Listener operation failed, retrying", "delay", delay.Round(time.Millisecond), "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
