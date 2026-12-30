// Package sendgrid delivers email via SendGrid's v3 Mail Send API.
package sendgrid

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Syluxso/byz-notifications/drivers"
)

// DefaultURL is SendGrid's production send endpoint.
const DefaultURL = "https://api.sendgrid.com/v3/mail/send"

// Driver implements drivers.Provider for SendGrid.
type Driver struct {
	BaseURL string
	HTTP    *http.Client
}

// New builds a SendGrid driver. Empty baseURL uses DefaultURL.
func New(baseURL string, client *http.Client) *Driver {
	if baseURL == "" {
		baseURL = DefaultURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &Driver{BaseURL: baseURL, HTTP: client}
}

func (d *Driver) ID() string { return "sendgrid" }

type address struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

func (d *Driver) Send(ctx context.Context, creds map[string]string, msg drivers.Message) error {
	payload := map[string]any{
		"personalizations": []map[string]any{
			{"to": []address{{Email: msg.ToEmail, Name: strings.TrimSpace(msg.ToName)}}},
		},
		"from":    address{Email: creds["fromEmail"], Name: strings.TrimSpace(creds["fromName"])},
		"subject": msg.Subject,
		"content": []map[string]string{{"type": "text/html", "value": msg.HTMLBody}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.BaseURL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+creds["apiKey"])
	req.Header.Set("Content-Type", "application/json")

	resp, err := d.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return &drivers.UpstreamError{Status: resp.StatusCode, Body: string(body)}
}
