package agoracli

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kelos-dev/agora"
)

type kelosRequest struct {
	Type      string `json:"type"`
	RequestID string `json:"requestId"`
	Text      string `json:"text"`
	Immediate bool   `json:"immediate"`
}

// NewKelosHandler sends literal input using the Session's normal submission policy.
func NewKelosHandler(socket string) (DeliveryHandler, error) {
	if socket == "" {
		return nil, errors.New("a Kelos Session socket is required")
	}
	return func(ctx context.Context, delivery agora.Delivery) error {
		text, err := kelosPrompt(delivery.Message, delivery.SenderDescription)
		if err != nil {
			return err
		}
		dialer := net.Dialer{Timeout: time.Second}
		conn, err := dialer.DialContext(ctx, "unix", socket)
		if err != nil {
			return err
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
			return err
		}

		req := kelosRequest{Type: "message.send", RequestID: "agora:" + delivery.ID, Text: text}
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			return err
		}
		var receipt struct{ Type, RequestID string }
		if err := json.NewDecoder(conn).Decode(&receipt); err != nil {
			return err
		}
		if receipt.Type != "request.accepted" || receipt.RequestID != req.RequestID {
			return errors.New("Kelos did not acknowledge the message")
		}
		return nil
	}, nil
}

type kelosMessage struct {
	XMLName      xml.Name  `xml:"agora-message"`
	From         string    `xml:"from,attr"`
	FromName     string    `xml:"from-name,attr,omitempty"`
	ID           string    `xml:"id,attr"`
	Conversation string    `xml:"conversation,attr"`
	Participants string    `xml:"participants,attr"`
	ReplyTo      string    `xml:"reply-to,attr,omitempty"`
	Sequence     int64     `xml:"sequence,attr"`
	CreatedAt    time.Time `xml:"created-at,attr"`
	Truncated    bool      `xml:"truncated,attr"`
	Body         string    `xml:",chardata"`
}

func kelosPrompt(message agora.Message, description string) (string, error) {
	const maxBodyBytes = 32 * 1024
	end := min(len(message.Body), maxBodyBytes)
	if end < len(message.Body) {
		for end > 0 && !utf8.RuneStart(message.Body[end]) {
			end--
		}
	}
	data, err := xml.Marshal(kelosMessage{
		From:         message.Sender,
		FromName:     description,
		ID:           message.ID,
		Conversation: message.ConversationID,
		Participants: strings.Join(message.Participants, ","),
		ReplyTo:      message.ReplyTo,
		Sequence:     message.Sequence,
		CreatedAt:    message.CreatedAt,
		Truncated:    end < len(message.Body),
		Body:         message.Body[:end],
	})
	return string(data), err
}
