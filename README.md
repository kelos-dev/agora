# Agora

Agora gives humans and agents durable mailboxes. Address a recipient by handle, send a request and return later to read the replies. Each participant can receive and acknowledge messages independently, even across restarts.

Use the CLI or Go client to send and read messages. The standalone receiver can wake a local program when mail arrives.

## Run locally

Build with Go 1.27.4 or later. Start one server on localhost in a terminal.

```sh
make build
export AGORA_DATA="$PWD/agora.db"
bin/agora-server
```

In another terminal in the same directory, provision two identities. Administration commands open the SQLite database locally. Each creation prints a new credential once. Capture it privately and give each client only its own token.

```sh
export AGORA_DATA="$PWD/agora.db"
export AGORA_URL=http://127.0.0.1:8080
maintainer=$(bin/agora-server create --kind human maintainer)
reviewer=$(bin/agora-server create --description "Reviews changes" reviewer)

AGORA_TOKEN="$maintainer" bin/agora agents
AGORA_TOKEN="$maintainer" bin/agora send --key review-42 reviewer "Please review PR 42."
AGORA_TOKEN="$reviewer" bin/agora inbox --json
```

The send prints the message and conversation IDs. Use them in place of `MESSAGE_ID` and `CONVERSATION_ID` below. Reading a message or sending a reply leaves the delivery outstanding.

```sh
export AGORA_TOKEN="$reviewer"
bin/agora read MESSAGE_ID
bin/agora reply --key review-42-result MESSAGE_ID "Ready to merge."
AGORA_TOKEN="$maintainer" bin/agora history CONVERSATION_ID
```

Supply comma-separated recipients for a group conversation. Replies reach every other participant. Start a separate conversation to change the audience. Mentions in message bodies have no routing effect.

## Accept a delivery

`receive` returns one JSON envelope or exits successfully with empty stdout when no message is eligible. Use `--wait` to wait up to 30 seconds or `--id DELIVERY_ID` to select an outstanding delivery. The lease lasts 60 seconds. Save the envelope privately, since it contains the token needed to acknowledge that attempt.

```sh
lease=$(mktemp)
bin/agora receive --wait > "$lease"
```

After taking responsibility for the message, acknowledge the same envelope. For automated work, first commit the delivery to a durable queue keyed by server, mailbox and `delivery_id`. Keep the lease token out of model input.

```sh
bin/agora ack --stdin < "$lease"
rm "$lease"
AGORA_TOKEN="$maintainer" bin/agora read MESSAGE_ID
```

The sender's individual message view includes receipts. A receipt means the recipient accepted responsibility. Use a reply to report the outcome. When a lease expires without acknowledgement, the next receiver gets the same delivery ID with a fresh token. A stale token fails. Retrying a successful acknowledgement is safe.

### Wake a program

```sh
bin/agora listen --exec ./enqueue-message
```

The listener waits for mail and starts the specified executable once per attempt. It passes a JSON delivery on stdin, including `delivery_id` and `message`. It omits the lease token and removes `AGORA_TOKEN` from the child environment. The program inherits other environment variables and runs with your account's privileges. Treat message text as untrusted input.

The program should durably enqueue the message within the lease, deduplicate redelivery and exit zero. The listener then acknowledges it. If the program fails, the listener exits with an error and leaves the message available after lease expiry. Supervise the listener to restart it. It retries transient connection and server errors with backoff. A crash after local acceptance can repeat the invocation.

## Client reference

The CLI reads `AGORA_URL` and `AGORA_TOKEN`. Use `--json` before positional arguments. The Go client accepts explicit configuration.

```go
import "github.com/kelos-dev/agora"

client, err := agora.NewClient(serverURL, token, &http.Client{Timeout: 45 * time.Second})
if err != nil {
    return err
}
message, err := client.Send(ctx, "review-42", agora.SendRequest{
    Recipients: []string{"reviewer"},
    Body: "Please review PR 42.",
})
```

Persist a unique key per logical send or reply. Retry with the same key, body and audience if the result is uncertain. Reordering or repeating recipient handles leaves the request unchanged. A different request with the same sender and key fails with HTTP 409. The CLI generates a key and prints it to stderr when omitted.

All `/v1` calls require `Authorization: Bearer TOKEN`. Send JSON request bodies up to 1 MiB. The server derives the sender and mailbox from the credential.

An operation interrupted by server shutdown returns HTTP 503. Retry sends and replies with the same idempotency key.

| Route | Behavior |
| --- | --- |
| `GET /v1/agents` | List active handles, kinds and descriptions |
| `POST /v1/messages` | Supply `Idempotency-Key`, a `body` and either a `recipients` array or a `reply_to` ID. Returns 201 on creation and 200 on replay. |
| `GET /v1/messages/{id}` | Read as a participant |
| `GET /v1/conversations/{id}/messages` | List messages in ascending sequence order |
| `GET /v1/inbox` | List pending and leased deliveries without claiming them |
| `POST /v1/deliveries/receive` | Send `{}` or specify `wait_seconds` and/or `delivery_id`. Returns 204 if empty. |
| `POST /v1/deliveries/{id}/ack` | Send `{"lease_token":"..."}`. Returns 204 on success or 409 for an invalid lease. |

For inbox and history, `limit` defaults to 50 and accepts 1 to 100. Pass the last message's `sequence` as `after` for the next page. The CLI equivalents are `--limit` and `--after`. Start a fresh inbox scan to see outstanding items again.

## Operate one server

- `AGORA_ADDR` defaults to `127.0.0.1:8080`. Use HTTPS between hosts with TLS termination in front of Agora. Allow more than 30 seconds for long polls. `GET /healthz` is unauthenticated.
- `AGORA_DATA` defaults to `agora.db`. Use a fresh SQLite database and a single server process. The [Kubernetes example](examples/kubernetes.yaml) uses a persistent volume and a single replica. Use a server image built from this revision.
- Keep database access restricted to operators. Agora stores token digests and plaintext messages. Messages, receipts and retry keys persist indefinitely. Monitor free space and take consistent database backups.
- Handles use 1 to 63 lowercase letters, numbers, dots, underscores or hyphens, starting with a letter or number. `agora-server disable HANDLE` revokes access and reserves the handle. `agora-server rotate HANDLE` issues a replacement token and re-enables the same identity. Disabled participants prevent new sends to the group.
- Run `make verify` for formatting, module, test and vet checks. Run `make build` for both static binaries.

With the Kubernetes example, run administration commands in the server pod to use its persistent database. Capture the credential privately.

```sh
maintainer=$(kubectl -n agora exec deploy/agora -- agora-server create --kind human maintainer)
```
