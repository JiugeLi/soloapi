package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/smtp"
	"strings"
	"sync"
)

// EmailMessage describes a transactional auth email (verification code or password reset).
type EmailMessage struct {
	To      string
	Subject string
	Body    string
	Code    string
	Purpose string
}

// Mailer delivers transactional authentication emails.
type Mailer interface {
	Send(ctx context.Context, msg EmailMessage) error
}

// NoopMailer records non-secret structured delivery logs when SMTP is not configured.
type NoopMailer struct{}

// Send logs that delivery was skipped because SMTP is unconfigured (never logs raw codes).
func (NoopMailer) Send(_ context.Context, msg EmailMessage) error {
	slog.Info("auth email delivery skipped (SMTP not configured)", "purpose", msg.Purpose, "to", msg.To)
	return nil
}

// SMTPMailer delivers transactional emails via SMTP.
type SMTPMailer struct {
	Host string
	Port string
	User string
	Pass string
	From string
}

// NewSMTPMailer constructs an SMTPMailer.
func NewSMTPMailer(host, port, user, pass, from string) *SMTPMailer {
	if strings.TrimSpace(port) == "" {
		port = "587"
	}
	if strings.TrimSpace(from) == "" {
		from = user
	}
	if strings.TrimSpace(from) == "" {
		from = "no-reply@soloapi.local"
	}
	return &SMTPMailer{
		Host: strings.TrimSpace(host),
		Port: strings.TrimSpace(port),
		User: strings.TrimSpace(user),
		Pass: pass,
		From: strings.TrimSpace(from),
	}
}

// Send transmits msg using net/smtp.
func (m *SMTPMailer) Send(_ context.Context, msg EmailMessage) error {
	addr := m.Host + ":" + m.Port
	var auth smtp.Auth
	if m.User != "" || m.Pass != "" {
		auth = smtp.PlainAuth("", m.User, m.Pass, m.Host)
	}
	payload := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n",
		m.From, msg.To, msg.Subject, msg.Body)
	return smtp.SendMail(addr, auth, m.From, []string{msg.To}, []byte(payload))
}

// MemoryMailer captures outgoing emails in memory for automated tests.
type MemoryMailer struct {
	mu       sync.Mutex
	messages []EmailMessage
}

// Send appends msg to the in-memory outbox.
func (m *MemoryMailer) Send(_ context.Context, msg EmailMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages = append(m.messages, msg)
	return nil
}

// Messages returns a snapshot of all sent emails.
func (m *MemoryMailer) Messages() []EmailMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]EmailMessage, len(m.messages))
	copy(out, m.messages)
	return out
}

// LastFor returns the most recent email captured for email and purpose.
func (m *MemoryMailer) LastFor(email, purpose string) (EmailMessage, bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.messages) - 1; i >= 0; i-- {
		msg := m.messages[i]
		if strings.ToLower(strings.TrimSpace(msg.To)) == email && msg.Purpose == purpose {
			return msg, true
		}
	}
	return EmailMessage{}, false
}
