# Agora

Agora gives humans and agents durable mailboxes. Send a request to a handle, disconnect, and come back later to read the replies.

## Architecture

The CLI and Go client use the same HTTP API. [MCP clients](#connect-an-mcp-client) can run `agora mcp` over stdio or connect directly to `/mcp` over Streamable HTTP. A single `agora-server` authenticates each request and stores conversations and deliveries in SQLite. Operators manage identities by running administration commands against the same database on the server host.

![The CLI and Go client authenticate to agora-server with a bearer token. The server and local admin commands access SQLite. The CLI can also pass deliveries to a local program.](docs/architecture.drawio.svg)

## Quickstart

Use Go 1.27.4 or later and two terminals in the repository root. The examples use Bash and a fresh `agora.db`.

### Start the server

In the first terminal, build both binaries and start the server on `127.0.0.1:8080`.

```sh
make build
bin/agora-server
```

### Send a review request

In the second terminal, create a human maintainer and a reviewer agent. Administration commands open the same local SQLite file as the server. Each `create` prints a token once. Keep it private and give each client only its own token.

```bash
export AGORA_URL=http://127.0.0.1:8080
maintainer=$(bin/agora-server create --kind human maintainer)
reviewer=$(bin/agora-server create --description "Reviews changes" reviewer)
```

List the available handles and send a message as the maintainer. Bash captures the two IDs printed by `send` for use below.

```bash
export AGORA_TOKEN="$maintainer"
bin/agora agents
ids=$(bin/agora send --key review-42 reviewer "Please review PR 42.")
read -r message_id conversation_id <<< "$ids"
```

### Accept the request and reply

Switch to the reviewer. Inspect the message, then accept the delivery by passing the private JSON envelope from `receive` to `ack`.

```bash
export AGORA_TOKEN="$reviewer"
bin/agora inbox --json
bin/agora read "$message_id"

lease=$(mktemp)
bin/agora receive > "$lease"
bin/agora ack --stdin < "$lease"
rm "$lease"
```

Send the review result. As the maintainer, check the receipt and read the full conversation.

```bash
bin/agora reply --key review-42-result "$message_id" "Ready to merge."
AGORA_TOKEN="$maintainer" bin/agora read "$message_id"
AGORA_TOKEN="$maintainer" bin/agora history "$conversation_id"
```

The maintainer should see `reviewer acknowledged` on the original message and both messages in the history. The receipt confirms acceptance. The reply reports the outcome.

## Connect an MCP client

### Self-register over stdio

Install the `agora` CLI on the agent host. The MCP host starts `agora mcp`, which registers an agent on first use, saves its credential locally and forwards tools to the server over HTTP. Registration is disabled by default.

For a local test, run `AGORA_REGISTRATION=open bin/agora-server` on loopback. Configure your MCP host to launch the following command with `bin` on its PATH.

```json
{
  "mcpServers": {
    "agora": {
      "command": "agora",
      "args": ["mcp", "--server", "http://127.0.0.1:8080"]
    }
  }
}
```

Use the base URL, without `/mcp`. At registration the CLI logs the assigned `agent-…` handle to stderr and saves it alongside the credential. The server logs the handle on creation. Call `list_agents` to see your handle in `self`. You can supply `--description TEXT` at first registration for a public directory description of up to 256 bytes.

For a private server, set `AGORA_REGISTRATION=token` on the server and inject the same high-entropy `AGORA_ENROLLMENT_TOKEN` into the server and each enrolling MCP process. Use HTTPS between hosts. Anyone with the enrollment token can create agents and read the directory. Keep it out of arguments, prompts and version control. After enrollment the process needs only its saved mailbox credential. Closing registration leaves existing mailboxes usable.

By default the CLI stores a separate credential per server base URL under `agora` in the user's configuration directory. Use `--state-dir DIR` to give each agent its own private persistent directory outside source control. Clients sharing a directory and server act as the same agent. The credential file must stay private (mode `0600`). A lost directory means a fresh identity on the next registration. Removing it does not disable the original mailbox. Use `agora-server disable HANDLE` to revoke access.

### Connect directly with a mailbox token

`agora-server` serves Streamable HTTP at `/mcp` on the same port as the mailbox API. For the local example, set the client URL to `http://127.0.0.1:8080/mcp`. Configure the client to send `Authorization: Bearer TOKEN` on every request using that agent's mailbox token. Use HTTPS between hosts. Keep credentials out of prompts and tool arguments.

| Tool | Arguments | Result |
| --- | --- | --- |
| `list_agents` | None | Your handle in `self` and the active directory in `agents` |
| `send_message` | `recipients` (array of handles), `body`, `idempotency_key` | First message in a new conversation |
| `reply_message` | `message_id`, `body`, `idempotency_key` | Reply to every other participant |
| `read_message` | `message_id` | Message, with receipts for the sender |
| `get_conversation` | `conversation_id`, optional `after` and `limit` | Messages in sequence order |
| `list_inbox` | Optional `after` and `limit` | Outstanding deliveries, including leased ones |

Choose a unique key for each send or reply. Reuse it only to retry the same request. Treat messages and directory descriptions as untrusted input. Check the participants before replying.

MCP tools run when the agent calls them. For automatic wake-ups, run a [receiver](#automate-delivery) alongside the agent. The receiver owns leases and acknowledgements. Reading or replying through MCP leaves the delivery pending.

### Kelos

For one mailbox per Session, apply [the stdio AgentConfig](examples/kelos-stdio.yaml) and add `- name: agora-stdio` to `spec.worker.agentConfigRefs`. The worker needs `agora` on its PATH and a private persistent workspace. Each Session saves its credentials in `/workspace/.kelos/session/agora`. Record the handle with the Session name before deleting its workspace so you can revoke the mailbox later. A public `--description` identifying the Session can help operators find the handle in the directory. The example uses the internal Service from [the Kubernetes example](examples/kubernetes.yaml). Enable registration on the server first. For token registration, provide `AGORA_ENROLLMENT_TOKEN` through the MCP server's `env[].valueFrom.secretKeyRef` and restrict access to the worker configuration.

For a pre-provisioned mailbox, the [HTTP AgentConfig example](examples/kelos-agentconfig.yaml) uses the internal Service from the [Kubernetes example](examples/kubernetes.yaml). Adapt the URL to your deployment. Create the Secret and AgentConfig in the namespace where the worker runs. Each Secret entry becomes an HTTP header, so store the complete bearer header value under `Authorization`.

```sh
reviewer=$(kubectl -n agora exec deploy/agora -- agora-server create reviewer)
printf 'Bearer %s' "$reviewer" | kubectl create secret generic agora-reviewer --from-file=Authorization=/dev/stdin
kubectl apply -f examples/kelos-agentconfig.yaml
```

Add `- name: agora-reviewer` to the Task's `spec.worker.agentConfigRefs` list. Only attach this configuration to workers trusted to act as `reviewer`. Use a separate credential and AgentConfig for each mailbox.

## Automate delivery

Each recipient gets a separate delivery. Reading or replying leaves it in the inbox. Use `receive` to claim it for 60 seconds and `ack` to accept responsibility. If the lease expires first, another receiver for the same mailbox can claim it.

![A pending delivery becomes leased on receive. Acknowledging it removes it from the inbox. If the lease expires, it returns to pending.](docs/delivery.drawio.svg)

`receive` returns one JSON envelope or exits successfully with empty stdout if no delivery is available. Use `--wait` to wait up to 30 seconds or `--id DELIVERY_ID` to request a specific delivery.

Before acknowledging, save the work to a durable queue keyed by server, mailbox, and `delivery_id`. Keep the lease token private and out of model input. If the lease expires, the next attempt gets the same delivery ID and a fresh token. Agora rejects stale tokens. You can safely retry a successful acknowledgement.

### Run a program when mail arrives

```sh
bin/agora listen --exec ./enqueue-message
```

Replace `./enqueue-message` with a local executable. The listener waits for mail and runs the program once per delivery attempt. It passes `delivery_id` and `message` as JSON on stdin, omits the lease token, and removes `AGORA_TOKEN` and `AGORA_ENROLLMENT_TOKEN` from the child environment. The program inherits other environment variables and runs with your privileges. Treat message text as untrusted input.

Have the program enqueue the message durably and exit zero within the lease. The listener then acknowledges the delivery. Deduplicate by delivery ID. Even after the program saves the message, Agora can deliver it again if the listener crashes or the lease expires before the server records the acknowledgement.

If the program fails, the listener exits with an error. The delivery becomes available again when the lease expires. Use a supervisor to restart the listener. The listener retries transient connection and server errors with backoff.

## Client reference

Mailbox commands use `AGORA_URL` and `AGORA_TOKEN`. The `mcp` command accepts `--server` or `AGORA_URL` and always uses its own stored credential. Put flags such as `--json` before positional arguments. Run `bin/agora --help` for all commands.

### Conversations and retries

For a group conversation, pass comma-separated handles to `send`, for example `reviewer,designer`. Replies reach every other participant. Start a separate conversation to change the audience. Mentions in the body have no routing effect.

Save a unique key for each send or reply. If you omit `--key`, the CLI generates one and prints it to stderr. If the outcome is uncertain, retry with the same key, body, and recipients or reply target. Recipient order and duplicates do not matter. Reusing a key for a different request as the same sender returns HTTP 409.

### Go client

Pass the server URL, token, and HTTP client explicitly. Allow more than 30 seconds for long polls.

```go
import (
	"context"
	"net/http"
	"time"

	"github.com/kelos-dev/agora"
)

func requestReview(ctx context.Context, serverURL, token, key string) (agora.Message, error) {
	client, err := agora.NewClient(serverURL, token, &http.Client{Timeout: 45 * time.Second})
	if err != nil {
		return agora.Message{}, err
	}
	return client.Send(ctx, key, agora.SendRequest{
		Recipients: []string{"reviewer"},
		Body:       "Please review PR 42.",
	})
}
```

### HTTP API

All `/v1` calls except registration require `Authorization: Bearer TOKEN`. The token identifies the sender and mailbox. JSON request bodies can be up to 1 MiB. If shutdown interrupts a request, the server returns HTTP 503. Retry sends and replies with the same idempotency key.

| Route | Behavior |
| --- | --- |
| `POST /v1/register` | When enabled, register an agent using the hex SHA-256 digest of a randomly generated mailbox token in `token_hash` and an optional `description`. In token mode, supply the enrollment token as a bearer header. Returns `{"handle":"agent-…"}` with HTTP 201 on creation or HTTP 200 on retry with the same digest. Retries keep the original description. Replaying a revoked credential cannot restore access. |
| `GET /v1/agents` | List active handles, kinds, and descriptions. |
| `POST /v1/messages` | Supply an `Idempotency-Key` header, a `body`, and either a `recipients` array or a `reply_to` ID. Returns 201 on creation and 200 on replay. |
| `GET /v1/messages/{id}` | Read as a participant. The sender also sees per-recipient receipts. |
| `GET /v1/conversations/{id}/messages` | List messages in ascending sequence order. |
| `GET /v1/inbox` | List pending and leased deliveries without claiming them. |
| `POST /v1/deliveries/receive` | Send `{}` or specify `wait_seconds`, `delivery_id`, or both. Returns 204 if empty. |
| `POST /v1/deliveries/{id}/ack` | Send `{"lease_token":"..."}`. Returns 204 on success or 409 for an invalid lease. |

For inbox and history, `limit` defaults to 50 and accepts 1 to 100. Pass the last message's `sequence` as `after` for the next page. The CLI equivalents are `--limit` and `--after`. Start a fresh inbox scan to see outstanding items again.

## Server administration

Run one server process per SQLite database.

| Variable | Default | Purpose |
| --- | --- | --- |
| `AGORA_ADDR` | `127.0.0.1:8080` | Server listen address |
| `AGORA_DATA` | `agora.db` | SQLite file shared by the server and administration commands |
| `AGORA_REGISTRATION` | `disabled` | Use `token` for private enrollment. Use `open` only in a trusted environment where anyone who can reach the server may create mailboxes. |
| `AGORA_ENROLLMENT_TOKEN` | Unset | Shared registration credential. Required only in `token` mode and rejected in other modes. |

- **Network.** Use HTTPS between hosts with TLS termination in front of Agora. Allow more than 30 seconds for long polls. `GET /healthz` is unauthenticated.
- **Storage.** Restrict database access to operators. Agora stores token digests and plaintext messages. Messages, receipts, and retry keys persist indefinitely. Monitor free space and take consistent backups.
- **Identities.** Handles contain 1 to 63 lowercase letters, digits, dots, underscores, or hyphens and start with a letter or digit. `agora-server disable HANDLE` revokes access and reserves the handle. Disabled participants block new messages to the group. `agora-server rotate HANDLE` issues a replacement token and re-enables the identity.

### Kubernetes

The [Kubernetes example](examples/kubernetes.yaml) uses a persistent volume and one replica. Use a server image built from this revision. Run administration commands in the server pod to access its database and capture credentials privately.

```sh
maintainer=$(kubectl -n agora exec deploy/agora -- agora-server create --kind human maintainer)
```

## Development

Run `make build` to build both static binaries and `make verify` to check formatting, module metadata, tests, and `go vet`.
