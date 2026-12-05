package config

import (
	"strings"
	"testing"
)

func TestInvitationEmailValidation(t *testing.T) {
	valid := InvitationEmail{Host: "smtp.example.com", Port: 587, Username: "mailer", PasswordEnv: "GATEWAY_SMTP_PASSWORD", From: "Gateway <gateway@example.com>", ConsoleURL: "https://gateway.example.com"}
	if err := valid.ValidateDelivery(InvitationEmail{}); err != nil {
		t.Fatal(err)
	}
	if valid.EffectiveTLS() != "starttls" || valid.ExpiryHours() != 72 {
		t.Fatal("defaults", valid.EffectiveTLS(), valid.ExpiryHours())
	}
	for name, change := range map[string]func(*InvitationEmail){
		"plaintext remote":         func(e *InvitationEmail) { e.TLS = "plaintext" },
		"unknown mode":             func(e *InvitationEmail) { e.TLS = "none" },
		"bad host":                 func(e *InvitationEmail) { e.Host = "smtp example" },
		"port zero":                func(e *InvitationEmail) { e.Port = 0 },
		"username with CR":         func(e *InvitationEmail) { e.Username = "a\rb" },
		"two from addresses":       func(e *InvitationEmail) { e.From = "a@example.com, b@example.com" },
		"http console":             func(e *InvitationEmail) { e.ConsoleURL = "http://gateway.example.com" },
		"console with query":       func(e *InvitationEmail) { e.ConsoleURL = "https://gateway.example.com/?x=1" },
		"console with credentials": func(e *InvitationEmail) { e.ConsoleURL = "https://u:p@gateway.example.com" },
		"expiry too long":          func(e *InvitationEmail) { e.DefaultExpiryHours = 169 },
		"bad env name":             func(e *InvitationEmail) { e.PasswordEnv = "not a name" },
	} {
		e := valid
		change(&e)
		if err := e.ValidateDelivery(InvitationEmail{}); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	// Plaintext and http are accepted only for loopback with the boot trust.
	local := valid
	local.Host, local.TLS, local.ConsoleURL = "127.0.0.1", "plaintext", "http://localhost:8080"
	if err := local.ValidateDelivery(InvitationEmail{}); err == nil {
		t.Fatal("plaintext without the boot allowance")
	}
	if err := local.ValidateDelivery(InvitationEmail{AllowPlaintextLoopback: true}); err != nil {
		t.Fatal(err)
	}

	c := &Config{Features: map[string]bool{"invitation_email": true}}
	if err := c.validateInvitationEmail(); err == nil || !strings.Contains(err.Error(), "user_invitations") {
		t.Fatal("dependency", err)
	}
	c.Features["user_invitations"] = true
	if err := c.validateInvitationEmail(); err == nil {
		t.Fatal("PostgreSQL is required")
	}
	c.Features["invitation_email"] = false
	c.Admin.InvitationEmail = &InvitationEmail{AllowedPrivateCIDRs: []string{"8.8.8.0/24"}}
	if err := c.validateInvitationEmail(); err == nil {
		t.Fatal("public CIDR accepted")
	}
	// A block with only the boot trust is valid: delivery may come from the
	// console.
	c.Admin.InvitationEmail = &InvitationEmail{AllowedPrivateCIDRs: []string{"10.0.0.0/8"}, AllowPlaintextLoopback: true}
	if err := c.validateInvitationEmail(); err != nil {
		t.Fatal(err)
	}
}
