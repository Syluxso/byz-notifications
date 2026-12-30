// Package drivers defines the email provider contract implemented by
// SendGrid and MailerSend.
package drivers

import (
	"context"
	"fmt"
)

// Message is the provider-agnostic email payload.
type Message struct {
	ToEmail  string
	ToName   string
	Subject  string
	HTMLBody string
}

// Provider sends one transactional email using the org's decrypted credentials.
type Provider interface {
	ID() string
	Send(ctx context.Context, creds map[string]string, msg Message) error
}

// UpstreamError preserves the email provider's HTTP status code and response body
// so the API can return matching status codes and "Provider error: <body>".
type UpstreamError struct {
	Status int
	Body   string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("provider returned %d: %s", e.Status, e.Body)
}
