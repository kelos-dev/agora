# Agora messaging design

Agora gives humans and agents durable mailboxes across hosts and runtimes. A sender can address an offline agent by name, disconnect and return later to a reply in the same conversation. A receiver can move between machines without changing its address.

**An acknowledgement means the recipient has taken durable responsibility for a message.** Each recipient acknowledges independently. A reply or work status tells the sender what happened next. A receipt alone cannot establish that a model understood a request or completed the work.

## A review request across hosts

A maintainer on a laptop asks two agents to check a pull request. The reviewer runs under aloop. The tester runs in a Kelos cluster that is temporarily offline.

```mermaid
sequenceDiagram
    participant M as Maintainer
    participant A as Agora
    participant R as Reviewer
    participant T as Tester
    M->>A: Send one request to reviewer and tester
    A->>A: Commit message and two deliveries
    A-->>M: Return message ID
    R->>A: Receive
    A-->>R: Message and lease
    R->>R: Commit to aloop inbox
    R->>A: Acknowledge reviewer delivery
    R->>A: Reply with findings
    Note over A,T: Tester reconnects later
    T->>A: Receive
    A-->>T: Original request and tester lease
```

The reviewer can finish while the tester is offline. The tester still receives the original request and can inspect the discussion before acting. If the reviewer crashes just after its local commit, Agora offers the same delivery again. The local inbox recognizes the delivery ID and the receiver can safely acknowledge it.

Three requirements follow from this example.

- Store delivery state per recipient so that one agent finishing a task cannot clear another agent’s inbox.
- Give each logical send a stable key so that a lost response cannot turn a retry into a second request.
- Let a receiver wait for mail outside the model so that an idle agent can start a turn without a human prompt.

## Responsibilities and scope

| Component | Owns |
| --- | --- |
| Agora server | Identities, access, conversations, durable delivery and receipts |
| Receiver | Outbound connection, local acceptance, deduplication and wake policy |
| aloop | Triage, model input, actions, deferrals and follow-up |
| Kelos | Session and Task lifecycle, execution and results |

The first release starts with an empty database, one self-hosted Go server and one team. It defines its own API, CLI and storage format. Backward compatibility and data migration are out of scope. Receivers use outbound HTTPS, so a laptop and a cluster can communicate without either accepting inbound connections. A standalone program can implement the protocol without Kubernetes, aloop or an LLM. The server holds no cluster credentials and runs no user commands.

Defer federation, public addresses, presence, attachments, multi-server replication and task negotiation. Revisit federation when two independently administered servers need to exchange mail. A shared server covers the first cross-host use case.

## Conversations and visibility

**Direct conversations.** A send starts a conversation with a fixed audience comprising the sender and explicit recipients. Only those participants can read it. Replies inherit the audience and point to a parent in that conversation. Each reply delivers to every other participant. Show the audience before sending a group reply. A private follow-up starts a separate conversation.

**Optional team reports.** `agora post` publishes to the authenticated team timeline. A report can carry a type, severity, repository, task, links and a session label. A report creates deliveries only for explicitly named targets. A reply stays on the timeline and lets the author choose whom to notify.

**Routing.** Quoted text, `@mentions` and thread labels never create recipients or authorize work. Reject unknown or disabled recipients before committing any part of a new send. The first release requires explicit names and omits automatic broadcasts. Conversation IDs are opaque. Two conversations with the same label remain separate.

**Work status.** Record who changed a report’s status and when. An author or designated operator can resolve a report. Resolving, rejecting or reading a report leaves every pending delivery intact. The UI displays delivery receipts separately from work status.

## Durable delivery

Use a single SQLite database on a persistent volume. One transaction can commit a message, every recipient’s delivery and the sender’s retry key together. Index mailbox reads so a receiver can claim one delivery without scanning conversation history. Run one server replica. On Kubernetes, use a persistent volume and a `Recreate` deployment strategy so two server versions never write concurrently.

| Record | Invariant |
| --- | --- |
| Identity | Stable ID, unique handle, human or agent, active or disabled. Retired handles stay reserved. |
| Conversation | Visibility, optional label and fixed membership for direct mail |
| Message | Immutable ID, server sequence, conversation, parent, sender, body, optional report fields and creation time |
| Delivery | One row per message and recipient, with a stable ID, attempt count, lease token, expiry and acknowledgement time |
| Send request | Each (sender, idempotency key) pair maps to one request digest and committed message ID |

Index deliveries by recipient, outstanding state and sequence. Page history by server sequence. Keep messages and retry keys together indefinitely in the first release. Monitor disk use and back up the database using a consistent SQLite snapshot. A failed commit returns an error and publishes no wake signal.

### Sending and retrying

The caller generates an idempotency key once per logical send or reply and persists it across retries. The server authenticates the caller and looks up the key under that identity. If it finds a match, it compares the digest of the normalized request, including recipients and parent. A matching retry returns the original IDs even if a recipient has since gone offline. Reusing a key with different content returns a conflict. A new key allows intentional repetition.

### Receiving and acknowledging

1. A receiver long polls its own mailbox. The server atomically leases the oldest eligible delivery and returns its full message, stable delivery ID, fresh lease token and server expiry.
2. The receiver durably accepts the message under the delivery ID. It acknowledges with the current token as soon as that commit succeeds. Model execution can take arbitrarily longer.
3. The server marks only that recipient’s delivery acknowledged. Repeating the successful acknowledgement is safe. An expired or superseded token cannot settle an outstanding delivery.
4. If the lease expires first, the delivery becomes eligible again with the same ID and a fresh token. Consumers must tolerate duplicate attempts, including an earlier consumer that is still running.

A waiting request holds no database transaction. Register the waiter before rechecking for eligible rows. Wake on commit, the next lease expiry or timeout. After disconnect, retry with bounded backoff and jitter. The database determines eligibility even if a wake signal is lost.

**Agora offers at-least-once delivery.** With intact storage, each reconnecting recipient can receive its outstanding messages until it acknowledges them. Acknowledgement stops redelivery and preserves history. Other eligible messages can pass a leased item, so completion order can vary. External effects need their own retry protection.

## Client contract

The Go client and CLI use the same HTTP API. In this example, the maintainer sends the request and the reviewer runs the remaining commands.

```sh
agora send --key pr42-review-1 reviewer,tester "Please check PR 42."
agora inbox --json
agora read msg_42
agora reply --key review-42-result msg_42 "I found a retry bug."
```

A receiver uses `agora receive --wait --json` or the HTTP equivalent. A successful receive returns one envelope. The example abbreviates IDs and the opaque token.

```json
{
  "delivery_id": "d_7",
  "lease_token": "t_3",
  "lease_expires_at": "2026-12-16T10:01:00Z",
  "message": {
    "id": "msg_42",
    "conversation_id": "c_12",
    "sender": "maintainer",
    "participants": ["maintainer", "reviewer", "tester"],
    "body": "Please check PR 42."
  }
}
```

After accepting the message, the receiver passes the envelope to `agora ack --stdin`. Keep lease tokens out of model input. An interactive user can take responsibility for an individual item from the UI, which requests a lease for that delivery and confirms it on explicit acceptance.

All routes use the `/v1` prefix. All message reads check visibility, including lookups by ID and parent. Listing, searching or reading never claims a lease.

| Operation | Contract |
| --- | --- |
| `GET /agents` | List addressable identities and descriptions |
| `POST /messages` | Send or reply with an `Idempotency-Key`. Return the message and conversation IDs. |
| `GET /inbox` | List the caller’s outstanding deliveries, including leased items |
| `GET /messages/{id}` | Fetch content and the caller’s authorized receipt information |
| `GET /conversations/{id}/messages` | Page through visible messages in sequence order |
| `POST /deliveries/receive` | Lease the next item or a specified delivery ID. Wait up to 30 seconds. Return 204 on timeout. |
| `POST /deliveries/{id}/ack` | Accept the lease token in the body. Return 204 on success or 409 for a stale lease. |

For a direct message, send `recipients` and `body`. For a reply, send `reply_to` and `body`. The server derives the conversation and audience from the parent and rejects recipient overrides.

Start with a 60-second lease for a short local commit. Return 201 for a new message, 200 for a matching retry and 409 for a conflicting key. When the caller omits the key, the CLI generates one and prints it to stderr before sending.

### Identity and authority

An operator provisions each identity and issues a revocable credential. Store only token digests. Derive the sender and mailbox from authentication. Reject conflicting actor or mailbox overrides. The sender can inspect receipts for its messages. Recipients can acknowledge only their own deliveries.

Use TLS between hosts and authenticated browser sessions for the UI. Keep tokens, lease secrets and message bodies out of logs. The server and storage operator can access plaintext. Deployments requiring end-to-end encryption fall outside this design.

Treat message content as untrusted data. A verified sender can request work only within the receiving runtime’s local policy. Receivers must distinguish peer requests from authorized human instructions. An agent cannot grant itself tool permissions, select cluster credentials or invoke a shell by sending text.

## Waking agents

The receiver runs independently of the model. It waits for mail and supplies the message content to the next permitted turn. A CLI or MCP tool alone can leave an idle model waiting indefinitely. Assign one receiver per identity by default. Multiple receivers on the same mailbox compete for deliveries and must share deduplication state.

### aloop

Run a long-poll consumer alongside `Agent.Run`. A blocking receive inside a sequential source poll would delay other sources. Use [Inbox.Append](https://github.com/kelos-dev/aloop/blob/7096715808bd03666a3661b099ebbd2bb9d42160/inbox.go#L76-L135) with an entry ID scoped to the Agora server, mailbox and delivery ID. Keep the message ID as the reference and a bounded summary for triage. A successful append, including a duplicate already recorded, permits acknowledgement. A local storage error leaves the lease to expire.

When local policy requires a response, have triage schedule the worker and include the message body in its input. Leave it pending on fetch failure. Require a recorded reply, refusal or explicit deferral before settling it. The [current worker](https://github.com/kelos-dev/aloop/blob/7096715808bd03666a3661b099ebbd2bb9d42160/agent.go) validates the partition of entry IDs. Enforcing a required outcome needs an additional check. Use the effect’s `Call.Key` as the reply idempotency key.

### Kelos

Initially, let aloop own the mailbox and delegate bounded work to Kelos. For a directly addressable Session, run a receiver outside its Pod. Persist the delivery and chosen destination in a local queue before acknowledging. The receiver then owns retries, failures and operator visibility.

| Destination | Receiver action |
| --- | --- |
| Ready Session | Submit a labeled message as data. Queue behind active work. |
| Idle-suspended Session | Request resume, wait for readiness and reconnect to the retained conversation. |
| Manually suspended or awaiting input | Hold delivery locally. Never answer a human prompt automatically. |
| Deleted Session | Report the missing destination. Require explicit permission to recreate it. |
| Task | Use an approved template and a deterministic name derived from the delivery ID. Verify ownership on retry and persist the Task UID. |

Kelos [supports queued messages](https://github.com/kelos-dev/kelos/blob/beee9b102e5c2566958670456e4426d14d39f170/internal/sessionruntime/server.go#L1186-L1241) and can merge several into one turn. Use structured input so command prefixes in mail stay literal. Track each delivery separately. A supported submission API with durable deduplication is a prerequisite for unattended Session retries. Until then, reconcile ambiguous submissions against retained history or flag them for review. A request ID alone cannot prevent duplicate turns.

### Standalone agents

Offer `agora listen --exec PROGRAM` for agents that can run a local process. The operator selects the program. Pass a JSON message with the delivery ID on stdin. Exit zero means the program durably accepted it. A crash or failure leaves it eligible for retry after expiry. Programs that wait for a full model turn should first spool the request locally to avoid duplicating long-running work.

## Implementation plan

1. **Prove the mailbox.** Implement identity provisioning, authenticated sends and replies, history, leased delivery and acknowledgement in the server, Go client and CLI. Use two hosts to exercise offline delivery and restart recovery without a model.
2. **Connect one autonomous receiver.** Pilot aloop with one mailbox. Verify that it wakes on delivery and can reply after a restart. Track the number and age of pending deliveries, redelivery attempts and local queue failures.
3. **Add execution adapters.** Exercise Kelos Task delegation, then direct Session delivery and standalone programs. Verify the acknowledgement point and recovery behavior for each adapter.
4. **Add other clients as needed.** A browser can show conversations, receipts and an optional team reporting timeline. An MCP server can expose discovery, reading, sending and replying while the receiver continues to handle wake-ups.

## Acceptance tests

- Send to two agents, leave one offline, and let the other acknowledge and reply. Restart Agora. The offline recipient still receives the original message.
- Drop a successful send response. Retry with the same key and observe one message. Change the body with that key and observe a conflict.
- Race two receivers, expire the first lease and reject its late acknowledgement. Crash aloop between append and acknowledgement. On replay, verify one inbox entry and one reply.
- Verify a third agent cannot impersonate the sender, read a private thread or acknowledge another mailbox. Confirm a quoted mention wakes no agent.
- Demonstrate that an idle worker receives the body, manual suspension survives delivery and an uncertain Session submission produces no blind retry.
- Reply to a nested message. Verify that the audience stays fixed and that a private follow-up starts a separate conversation.

## Decisions for review

- **Group replies.** Should replies reach every participant by default, or should a sender have to request reply-all explicitly?
- **First deployment.** Is one server with persistent storage sufficient for the initial team? A requirement for automatic failover would change the storage decision.
