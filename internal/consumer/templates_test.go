package consumer

import (
	"strings"
	"testing"
)

func TestTemplatesEscapingAndBranding(t *testing.T) {
	def := resolveBrand("")
	custom := resolveBrand("Acme")
	swell := resolveBrand("Swell")

	// Welcome template escapes HTML and switches copy for custom brand.
	wDef := welcomeEmailHTML(`<script>alert("x")</script>`, def)
	if strings.Contains(wDef, "<script>") || !strings.Contains(wDef, "&lt;script&gt;") {
		t.Fatalf("welcome template did not escape HTML: %s", wDef)
	}
	if !strings.Contains(wDef, "Byzantine") {
		t.Fatalf("default welcome missing brand: %s", wDef)
	}
	wCustom := welcomeEmailHTML("Ana", custom)
	if strings.Contains(wCustom, "workspace") || !strings.Contains(wCustom, "Acme") {
		t.Fatalf("custom welcome wrong copy: %s", wCustom)
	}

	// Password reset: Swell gets branded HTML, others get plain reset email.
	if got := passwordResetSubject(swell); got != "Reset your Swell password" {
		t.Fatalf("swell reset subject = %q", got)
	}
	if got := passwordResetSubject(custom); got != "Reset your password" {
		t.Fatalf("custom reset subject = %q", got)
	}
	swellHTML := passwordResetHTML("Kai", "https://swell.test/r?a=1&b=2", swell)
	if !strings.Contains(swellHTML, "Swell Swim School") || !strings.Contains(swellHTML, "a=1&amp;b=2") {
		t.Fatalf("swell reset html invalid: %s", swellHTML)
	}

	// Device templates omit Security -> Devices for custom brand.
	drDef := deviceRegisteredEmailHTML("Kai", "Laptop", "1.2.3.4", def)
	if !strings.Contains(drDef, "Security → Devices") || !strings.Contains(drDef, "1.2.3.4") {
		t.Fatalf("default device registered missing guidance/ip: %s", drDef)
	}
	drCustom := deviceRegisteredEmailHTML("Kai", "Laptop", "", custom)
	if strings.Contains(drCustom, "Security → Devices") {
		t.Fatalf("custom device registered should omit Byzantine path: %s", drCustom)
	}
	dvCustom := deviceRevokedEmailHTML("Kai", "Phone", "", custom)
	if strings.Contains(dvCustom, "Security → Devices") {
		t.Fatalf("custom device revoked should omit Byzantine path: %s", dvCustom)
	}

	// Intent template prefixes relative links and escapes message.
	intentHTML := intentEmailHTML("Kai", "Title", "<b>bold</b>", "/tasks/1")
	if strings.Contains(intentHTML, "<b>") || !strings.Contains(intentHTML, "https://app.byzantineapp.com/tasks/1") {
		t.Fatalf("intent html invalid: %s", intentHTML)
	}
}
