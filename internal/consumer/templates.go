package consumer

import (
	"fmt"
	"html"
	"strings"
)

type brand struct {
	name   string
	custom bool
}

func (b brand) html() string {
	return html.EscapeString(b.name)
}

func resolveBrand(raw string) brand {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" {
		return brand{name: trimmed, custom: true}
	}
	return brand{name: "Byzantine", custom: false}
}

func isSwell(b brand) bool {
	return b.custom && b.name == "Swell"
}

func displayNameOrDefault(raw string) string {
	if s := strings.TrimSpace(raw); s != "" {
		return s
	}
	return "there"
}

func welcomeEmailHTML(display string, b brand) string {
	tail := "Sign in anytime to access your workspace and stay on top of what matters."
	if b.custom {
		tail = "You can sign in anytime."
	}
	return fmt.Sprintf(
		`<div style="font-family:Helvetica,Arial,sans-serif;line-height:1.5;color:#151A20;">`+
			`<p>Hi %s,</p>`+
			`<p>Welcome to <strong>%s</strong>. Your account is ready.</p>`+
			`<p>%s</p>`+
			`<p style="margin-top:24px;color:#5C6874;font-size:13px;">— The %s team</p>`+
			`</div>`,
		html.EscapeString(display), b.html(), tail, b.html(),
	)
}

func deviceRegisteredEmailHTML(display, label, ip string, b brand) string {
	ipLine := ""
	if ip != "" {
		ipLine = "<br/>IP: " + html.EscapeString(ip)
	}
	advice := `If this was you, you can ignore this message. If not, sign in and revoke the device under <strong>Security → Devices</strong> (path <code>/app/security/devices</code>).`
	if b.custom {
		advice = "If this was you, you can ignore this message. If not, change your password right away."
	}
	return fmt.Sprintf(
		`<div style="font-family:Helvetica,Arial,sans-serif;line-height:1.5;color:#151A20;">`+
			`<p>Hi %s,</p>`+
			`<p>A new device signed in to your <strong>%s</strong> account.</p>`+
			`<p><strong>%s</strong>%s</p>`+
			`<p>%s</p>`+
			`<p style="margin-top:24px;color:#5C6874;font-size:13px;">— The %s team</p>`+
			`</div>`,
		html.EscapeString(display), b.html(), html.EscapeString(label), ipLine, advice, b.html(),
	)
}

func deviceRevokedEmailHTML(display, label, ip string, b brand) string {
	ipLine := ""
	if ip != "" {
		ipLine = "<br/>IP: " + html.EscapeString(ip)
	}
	advice := `If you did this, no further action is needed. If not, sign in and review your devices under <strong>Security → Devices</strong> (path <code>/app/security/devices</code>).`
	if b.custom {
		advice = "If you did this, no further action is needed. If not, change your password right away."
	}
	return fmt.Sprintf(
		`<div style="font-family:Helvetica,Arial,sans-serif;line-height:1.5;color:#151A20;">`+
			`<p>Hi %s,</p>`+
			`<p>A device was revoked on your <strong>%s</strong> account and signed out.</p>`+
			`<p><strong>%s</strong>%s</p>`+
			`<p>%s</p>`+
			`<p style="margin-top:24px;color:#5C6874;font-size:13px;">— The %s team</p>`+
			`</div>`,
		html.EscapeString(display), b.html(), html.EscapeString(label), ipLine, advice, b.html(),
	)
}

func passwordResetSubject(b brand) string {
	if isSwell(b) {
		return "Reset your Swell password"
	}
	return "Reset your password"
}

func passwordResetHTML(display, rawURL string, b brand) string {
	safeURL := html.EscapeString(rawURL)
	safeName := html.EscapeString(display)
	if !isSwell(b) {
		return fmt.Sprintf(
			`<p>Hi %s,</p>`+
				`<p>We received a request to reset your %s password.</p>`+
				`<p><a href="%s">Reset password</a></p>`+
				`<p>This link expires in one hour. If you did not request a reset, you can ignore this email.</p>`+
				`<p style="color:#888;font-size:12px;word-break:break-all;">%s</p>`,
			safeName, b.html(), safeURL, safeURL,
		)
	}
	return fmt.Sprintf(
		`<div style="margin:0;padding:0;background:#f7f5f1;">`+
			`<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="background:#f7f5f1;">`+
			`<tr><td align="center" style="padding:32px 16px;">`+
			`<table role="presentation" width="100%%" cellpadding="0" cellspacing="0" style="max-width:480px;background:#ffffff;border-radius:16px;">`+
			`<tr><td style="height:8px;background:#0e6b64;font-size:0;line-height:0;">&nbsp;</td></tr>`+
			`<tr><td align="center" style="padding:28px 32px 0;">`+
			`<img src="https://swellswim.dev/brand/swell-logo.jpg" width="72" height="72" alt="Swell Swim School" style="display:block;border:0;border-radius:36px;">`+
			`</td></tr>`+
			`<tr><td align="center" style="padding:16px 32px 0;font-family:Georgia,'Times New Roman',serif;font-size:28px;line-height:1.2;color:#10283d;">Reset your password</td></tr>`+
			`<tr><td style="padding:18px 32px 0;font-family:Helvetica,Arial,sans-serif;font-size:16px;line-height:1.5;color:#10283d;">Hi %s,</td></tr>`+
			`<tr><td style="padding:8px 32px 0;font-family:Helvetica,Arial,sans-serif;font-size:16px;line-height:1.5;color:#4d6474;">We received a request to reset your Swell Swim School password. This link expires in one hour.</td></tr>`+
			`<tr><td align="center" style="padding:24px 32px;">`+
			`<a href="%s" style="display:inline-block;background:#0e6b64;color:#ffffff;font-family:Helvetica,Arial,sans-serif;font-size:16px;font-weight:bold;text-decoration:none;padding:12px 22px;border-radius:999px;">Reset password</a>`+
			`</td></tr>`+
			`<tr><td style="padding:0 32px 8px;font-family:Helvetica,Arial,sans-serif;font-size:14px;line-height:1.5;color:#4d6474;">If you did not request a reset, you can ignore this email.</td></tr>`+
			`<tr><td style="padding:0 32px 24px;font-family:Helvetica,Arial,sans-serif;font-size:12px;line-height:1.45;color:#4d6474;word-break:break-all;">%s</td></tr>`+
			`<tr><td style="padding:16px 32px 20px;background:#d7f4ee;font-family:Helvetica,Arial,sans-serif;font-size:13px;line-height:1.45;color:#10283d;">Swell Swim School · Fresno<br><a href="mailto:Registration@swellswim.com" style="color:#0e6b64;text-decoration:none;">Registration@swellswim.com</a></td></tr>`+
			`</table></td></tr></table></div>`,
		safeName, safeURL, safeURL,
	)
}

func intentEmailHTML(display, title, message, link string) string {
	msgPart := ""
	if strings.TrimSpace(message) != "" {
		msgPart = "<p>" + html.EscapeString(message) + "</p>"
	}
	linkPart := ""
	if trimmed := strings.TrimSpace(link); trimmed != "" {
		href := trimmed
		if !strings.HasPrefix(href, "http") {
			href = "https://app.byzantineapp.com" + href
		}
		linkPart = fmt.Sprintf(`<p><a href="%s">Open in Byzantine</a></p>`, html.EscapeString(href))
	}
	return fmt.Sprintf(
		`<div style="font-family:Helvetica,Arial,sans-serif;line-height:1.5;color:#151A20;">`+
			`<p>Hi %s,</p>`+
			`<p><strong>%s</strong></p>`+
			`%s%s`+
			`<p style="margin-top:24px;color:#5C6874;font-size:13px;">— The Byzantine team</p>`+
			`</div>`,
		html.EscapeString(display), html.EscapeString(title), msgPart, linkPart,
	)
}
