package mailersend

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
			_, _ = w.Write([]byte(`{"message":"bad"}`))
		}
	}))
	defer srv.Close()

	d := New(srv.URL, srv.Client())
	err := d.Send(context.Background(),
		map[string]string{"apiKey": "ms.k", "fromEmail": "from@test", "fromName": "  "},
		drivers.Message{ToEmail: "to@test", ToName: "  Bob ", Subject: "Hi", HTMLBody: "<p>Hello</p>"},
	)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if auth != "Bearer ms.k" {
		t.Fatalf("auth = %q, want Bearer ms.k", auth)
	}
	from := body["from"].(map[string]any)
	if _, hasName := from["name"]; hasName {
		t.Fatalf("blank fromName should be omitted, got %#v", from)
	}
	to := body["to"].([]any)[0].(map[string]any)
	if to["name"] != "Bob" {
		t.Fatalf("expected trimmed toName Bob, got %#v", to)
	}
	if body["html"] != "<p>Hello</p>" {
		t.Fatalf("unexpected html field: %#v", body["html"])
	}

	code = http.StatusInternalServerError
	err = d.Send(context.Background(), map[string]string{"apiKey": "ms.k", "fromEmail": "from@test"}, drivers.Message{ToEmail: "to@test"})
	var up *drivers.UpstreamError
	if !errors.As(err, &up) || up.Status != http.StatusInternalServerError {
		t.Fatalf("expected UpstreamError(500), got %v", err)
	}
}
