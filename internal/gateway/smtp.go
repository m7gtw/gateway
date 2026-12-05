package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/smtp"
	"time"

	"github.com/m7gtw/gateway/internal/mcpclient"
)

// smtpTarget is one SMTP submission, shared by alert channels and
// invitation e-mail.
type smtpTarget struct {
	Host, Port string
	// Mode is implicit (TLS from the first byte), starttls (mandatory
	// upgrade) or plaintext (loopback only; the caller checks the boot
	// allowance before choosing it).
	Mode string
	// PlainLoopbackFallback keeps the historical alert-channel behavior: an
	// smtp:// channel whose loopback server offers no STARTTLS is sent in
	// plaintext when the boot policy allows it.
	PlainLoopbackFallback bool
	Username, Password    string
	From                  string
	To                    []string
	Policy                mcpclient.NetworkPolicy
	RootCAs               *x509.CertPool
}

var (
	errSMTPDestination = errors.New("smtp destination rejected")
	errSMTPTLSRequired = errors.New("smtp server does not offer STARTTLS")
)

// smtpDeliver connects through the IP guard, negotiates TLS as the mode
// requires before any credential or address is sent, authenticates and
// submits message. Errors are errSMTPDestination, errSMTPTLSRequired, a
// *textproto.Error reply or a network error.
func smtpDeliver(ctx context.Context, t smtpTarget, message []byte, fallbackTimeout time.Duration) error {
	conn, err := mcpclient.DialGuarded(ctx, t.Host, t.Port, t.Policy)
	if errors.Is(err, mcpclient.ErrTrust) {
		return errSMTPDestination
	}
	if err != nil {
		return err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(fallbackTimeout)
	}
	_ = conn.SetDeadline(deadline)
	tlsConfig := &tls.Config{ServerName: t.Host, MinVersion: tls.VersionTLS12, RootCAs: t.RootCAs}
	if t.Mode == "implicit" {
		conn = tls.Client(conn, tlsConfig)
	}
	client, err := smtp.NewClient(conn, t.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer client.Close()
	if t.Mode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsConfig); err != nil {
				return err
			}
		} else if !t.PlainLoopbackFallback {
			return errSMTPTLSRequired
		}
	}
	if t.Username != "" {
		// net/smtp refuses PLAIN over an unencrypted connection to a
		// non-loopback host, a second guard behind the mode checks.
		if err := client.Auth(smtp.PlainAuth("", t.Username, t.Password, t.Host)); err != nil {
			return err
		}
	}
	if err := client.Mail(t.From); err != nil {
		return err
	}
	for _, to := range t.To {
		if err := client.Rcpt(to); err != nil {
			return err
		}
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(message); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	_ = client.Quit()
	return nil
}

// isLoopbackHost reports whether host names the local machine.
func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
