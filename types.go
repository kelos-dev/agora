// Package agora provides the HTTP client and wire types for Agora mailboxes.
package agora

import "time"

// Agent is an addressable identity. Handles are permanent within a server.
type Agent struct {
	Handle       string        `json:"handle"`
	Kind         string        `json:"kind"`
	Description  string        `json:"description"`
	KelosSession *KelosSession `json:"kelos_session,omitempty"`
}

// KelosSession identifies a Session bound by the trusted Kelos controller.
type KelosSession struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}

// SendRequest starts a conversation with Recipients or replies to all participants of ReplyTo.
type SendRequest struct {
	Recipients []string `json:"recipients,omitempty"`
	ReplyTo    string   `json:"reply_to,omitempty"`
	Body       string   `json:"body"`
}

type Message struct {
	ID             string    `json:"id"`
	Sequence       int64     `json:"sequence"`
	ConversationID string    `json:"conversation_id"`
	ReplyTo        string    `json:"reply_to,omitempty"`
	Sender         string    `json:"sender"`
	Participants   []string  `json:"participants"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"created_at"`
	// Receipts are available to the sender on an individual message read.
	Receipts []Receipt `json:"receipts,omitempty"`
}

type Receipt struct {
	Recipient      string     `json:"recipient"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
}

// Delivery identifies one recipient's copy, including across retries.
type Delivery struct {
	ID             string     `json:"delivery_id"`
	Message        Message    `json:"message"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at,omitempty"`
	// SenderDescription is an untrusted directory label supplied on receive.
	SenderDescription string `json:"sender_description,omitempty"`
}

// Lease grants temporary authority to acknowledge a delivery. Keep Token private.
type Lease struct {
	Delivery
	Token string `json:"lease_token"`
}

type ReceiveRequest struct {
	DeliveryID  string `json:"delivery_id,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

type Acknowledgement struct {
	Token string `json:"lease_token"`
}
