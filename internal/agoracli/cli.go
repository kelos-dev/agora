package agoracli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/kelos-dev/agora"
)

const Usage = `Usage: agora COMMAND [options]
  mcp --server URL [--state-dir DIR] [--description TEXT] [--on-message kelos | --on-message-exec PROGRAM]
  agents
  send [--key KEY] HANDLE[,HANDLE...] BODY
  reply [--key KEY] MESSAGE_ID BODY
  read MESSAGE_ID
  inbox [--after SEQUENCE] [--limit N]
  history [--after SEQUENCE] [--limit N] CONVERSATION_ID
  receive [--wait] [--id DELIVERY_ID]
  ack --stdin
  listen (--exec PROGRAM | --on-message kelos) [--server URL] [--state-dir DIR] [--description TEXT]

MCP and listen --state-dir share a self-registered mailbox. Set AGORA_ENROLLMENT_TOKEN for private registration.
For other commands set AGORA_URL and AGORA_TOKEN. Use --json for machine-readable output.
Receive always returns JSON and prints nothing when the mailbox is empty.`

type CLI struct {
	Client *agora.Client
	In     io.Reader
	Out    io.Writer
	Err    io.Writer
}

func (c CLI) Run(ctx context.Context, args []string) error {
	if c.Client == nil || c.In == nil || c.Out == nil || c.Err == nil {
		return errors.New("Agora client and command streams are required")
	}
	if len(args) == 0 {
		return errors.New(Usage)
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(c.Err)
	fs.Usage = func() { fmt.Fprintln(c.Err, Usage) }
	asJSON := fs.Bool("json", false, "output JSON")
	var key, id string
	var after int64
	var limit int
	var wait, stdin bool
	arity := 0
	switch cmd {
	case "agents":
	case "send", "reply":
		arity = 2
		fs.StringVar(&key, "key", "", "idempotency key")
	case "read":
		arity = 1
	case "inbox", "history":
		if cmd == "history" {
			arity = 1
		}
		fs.Int64Var(&after, "after", 0, "server sequence")
		fs.IntVar(&limit, "limit", 50, "maximum items")
	case "receive":
		fs.StringVar(&id, "id", "", "delivery ID")
		fs.BoolVar(&wait, "wait", false, "wait up to 30 seconds")
	case "ack":
		fs.BoolVar(&stdin, "stdin", false, "read lease from stdin")
	default:
		return errors.New(Usage)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != arity {
		return errors.New(Usage)
	}
	enc := json.NewEncoder(c.Out)
	switch cmd {
	case "agents":
		agents, err := c.Client.Agents(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			return enc.Encode(agents)
		}
		for _, a := range agents {
			fmt.Fprintf(c.Out, "%s\t%s\t%q", a.Handle, a.Kind, a.Description)
			if session := a.KelosSession; session != nil {
				fmt.Fprintf(c.Out, "\tkelos_session=%s/%s uid=%s", session.Namespace, session.Name, session.UID)
			}
			fmt.Fprintln(c.Out)
		}
	case "send", "reply":
		req := agora.SendRequest{Body: fs.Arg(1)}
		if cmd == "send" {
			req.Recipients = strings.Split(fs.Arg(0), ",")
		} else {
			req.ReplyTo = fs.Arg(0)
			parent, err := c.Client.Read(ctx, req.ReplyTo)
			if err != nil {
				return err
			}
			fmt.Fprintln(c.Err, "Conversation participants:", strings.Join(parent.Participants, ", "))
		}
		if key == "" {
			key = rand.Text()
			fmt.Fprintln(c.Err, "Idempotency-Key:", key)
		}
		m, err := c.Client.Send(ctx, key, req)
		if err != nil {
			return err
		}
		if *asJSON {
			return enc.Encode(m)
		}
		fmt.Fprintln(c.Out, m.ID, m.ConversationID)
	case "read":
		m, err := c.Client.Read(ctx, fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			return enc.Encode(m)
		}
		c.printMessage(m)
		for _, r := range m.Receipts {
			state := "pending"
			if r.AcknowledgedAt != nil {
				state = "acknowledged"
			}
			fmt.Fprintln(c.Out, r.Recipient, state)
		}
	case "inbox":
		ds, err := c.Client.Inbox(ctx, after, limit)
		if err != nil {
			return err
		}
		if *asJSON {
			return enc.Encode(ds)
		}
		for _, d := range ds {
			fmt.Fprint(c.Out, d.ID, " ")
			c.printMessage(d.Message)
		}
	case "history":
		ms, err := c.Client.History(ctx, fs.Arg(0), after, limit)
		if err != nil {
			return err
		}
		if *asJSON {
			return enc.Encode(ms)
		}
		for _, m := range ms {
			c.printMessage(m)
		}
	case "receive":
		req := agora.ReceiveRequest{DeliveryID: id}
		if wait {
			req.WaitSeconds = 30
		}
		lease, err := c.Client.Receive(ctx, req)
		if err != nil || lease == nil {
			return err
		}
		return enc.Encode(lease)
	case "ack":
		if !stdin {
			return errors.New("ack requires --stdin")
		}
		var lease agora.Lease
		dec := json.NewDecoder(c.In)
		if dec.Decode(&lease) != nil || dec.Decode(new(any)) != io.EOF || lease.ID == "" || lease.Token == "" {
			return errors.New("expected one lease from agora receive")
		}
		return c.Client.Ack(ctx, lease.ID, lease.Token)
	}
	return nil
}

func (c CLI) printMessage(m agora.Message) {
	fmt.Fprintf(c.Out, "%d %s %s %s: %q\n", m.Sequence, m.ID, m.ConversationID, m.Sender, m.Body)
}
