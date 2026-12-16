// Package mail sends the app's email: through Resend in production, through
// plain SMTP to a local catcher in development, and into memory in tests.
package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	netmail "net/mail"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Message is one plain-text email to one person.
type Message struct {
	To      string
	Subject string
	Text    string
}

// Sender sends email.
type Sender interface {
	Send(ctx context.Context, message Message) error
}

// Config says how to send. Exactly one of ResendAPIKey and SMTPAddr is set.
type Config struct {
	// From is the sender, as an address or as "Name <address>".
	From         string
	ResendAPIKey string
	SMTPAddr     string
}

// New returns the sender the configuration asks for.
func New(config Config) (Sender, error) {
	from, err := netmail.ParseAddress(config.From)
	if err != nil {
		return nil, fmt.Errorf("mail sender %q: %w", config.From, err)
	}
	switch {
	case config.ResendAPIKey != "" && config.SMTPAddr != "":
		return nil, errors.New("mail: both Resend and SMTP are configured; choose one")
	case config.ResendAPIKey != "":
		return &resend{
			apiKey:   config.ResendAPIKey,
			from:     config.From,
			endpoint: "https://api.resend.com/emails",
			client:   &http.Client{Timeout: 20 * time.Second},
		}, nil
	case config.SMTPAddr != "":
		return &smtpSender{addr: config.SMTPAddr, from: from}, nil
	}
	return nil, errors.New("mail: neither Resend nor SMTP is configured")
}

// resend sends through Resend's HTTP API.
type resend struct {
	apiKey, from, endpoint string
	client                 *http.Client
}

func (r *resend) Send(ctx context.Context, message Message) error {
	body, err := json.Marshal(map[string]any{
		"from":    r.from,
		"to":      []string{message.To},
		"subject": message.Subject,
		"text":    message.Text,
	})
	if err != nil {
		return fmt.Errorf("encode email: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build email request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // nothing useful to do on a failed close
	if resp.StatusCode/100 != 2 {
		reason, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<10))
		return fmt.Errorf("send email: Resend answered %s: %s", resp.Status, strings.TrimSpace(string(reason)))
	}
	return nil
}

// smtpSender hands mail to an SMTP server with no sign-in and no
// encryption. It is for the local mail catcher only.
type smtpSender struct {
	addr string
	from *netmail.Address
}

func (s *smtpSender) Send(ctx context.Context, message Message) error {
	data, err := compose(s.from, message, time.Now())
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("connect to mail server: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	host, _, _ := net.SplitHostPort(s.addr)
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("greet mail server: %w", err)
	}
	defer client.Close() //nolint:errcheck // Quit below is the orderly end

	if err := client.Mail(s.from.Address); err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	if err := client.Rcpt(message.To); err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	body, err := client.Data()
	if err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	if _, err := body.Write(data); err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	if err := body.Close(); err != nil {
		return fmt.Errorf("send email: %w", err)
	}
	return client.Quit()
}

// compose writes a message in the form mail servers exchange.
func compose(from *netmail.Address, message Message, now time.Time) ([]byte, error) {
	// A line break in a header would let whoever chose the value add
	// headers of their own.
	if strings.ContainsAny(message.To+message.Subject, "\r\n") {
		return nil, errors.New("compose email: line break in a header")
	}
	_, domain, _ := strings.Cut(from.Address, "@")

	var out bytes.Buffer
	header := func(name, value string) { fmt.Fprintf(&out, "%s: %s\r\n", name, value) }
	header("From", from.String())
	header("To", (&netmail.Address{Address: message.To}).String())
	header("Subject", mime.QEncoding.Encode("utf-8", message.Subject))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+uuid.NewString()+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	out.WriteString("\r\n")

	body := quotedprintable.NewWriter(&out)
	if _, err := body.Write([]byte(strings.ReplaceAll(message.Text, "\n", "\r\n"))); err != nil {
		return nil, fmt.Errorf("compose email: %w", err)
	}
	if err := body.Close(); err != nil {
		return nil, fmt.Errorf("compose email: %w", err)
	}
	return out.Bytes(), nil
}

// Memory keeps messages instead of sending them. Tests use it.
type Memory struct {
	mu   sync.Mutex
	sent []Message
	// Err, if set, is returned by Send, and nothing is kept.
	Err error
}

// Send keeps the message.
func (m *Memory) Send(_ context.Context, message Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	m.sent = append(m.sent, message)
	return nil
}

// Sent returns the messages sent so far, oldest first.
func (m *Memory) Sent() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Message(nil), m.sent...)
}
