package sendgrid

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Syluxso/byz-notifications/drivers"
)

func TestSendPayloadAndErrors(t *testing.T) {
	var auth string
	var body map[string]any
	code := http.StatusAccepted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(code)
		if code >= 400 {
			_, _ = w.Write([]byte(`{"error":"bad"}`))
		}
	}))
	defer srv.Close()

	d := New(srv.URL, srv.Client())
	err := d.Send(context.Background(),
		map[string]string{"apiKey": "SG.k", "fromEmail": "from@test", "fromName": "   "},
		drivers.Message{ToEmail: "to@test", ToName: "  Jane  ", Subject: "Hi", HTMLBody: "<p>Hello</p>"},
	)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if auth != "Bearer SG.k" {
		t.Fatalf("auth = %q, want Bearer SG.k", auth)
	}
	from := body["from"].(map[string]any)
	if _, hasName := from["name"]; hasName {
		t.Fatalf("blank fromName should be omitted, got %#v", from)
	}
	to := body["personalizations"].([]any)[0].(map[string]any)["to"].([]any)[0].(map[string]any)
	if to["name"] != "Jane" {
		t.Fatalf("expected trimmed toName Jane, got %#v", to)
	}

	code = http.StatusBadRequest
	err = d.Send(context.Background(), map[string]string{"apiKey": "SG.k", "fromEmail": "from@test"}, drivers.Message{ToEmail: "to@test"})
	var up *drivers.UpstreamError
	if !errors.As(err, &up) || up.Status != http.StatusBadRequest {
		t.Fatalf("expected UpstreamError(400), got %v", err)
	}
}
