// Package mail delivers transactional and operational email.
package mail

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"text/template"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

//go:embed templates/*.txt
var templateFiles embed.FS

// Message is one plain-text email.
type Message struct {
	To      []string
	Subject string
	Text    string
}

// Client delivers messages through one SMTP account.
type Client struct {
	transport  *transport
	templates  *template.Template
	recipients []string
}

// New validates the SMTP configuration. An unset host disables email delivery.
func New(cfg config.SMTPConfig) (*Client, error) {
	transport, err := newTransport(cfg)
	if err != nil || transport == nil {
		return nil, err
	}
	templates, err := template.ParseFS(templateFiles, "templates/*.txt")
	if err != nil {
		return nil, err
	}
	return &Client{transport: transport, templates: templates, recipients: cfg.Recipients}, nil
}

// Send delivers one message to explicit recipients.
func (c *Client) Send(ctx context.Context, message Message) error {
	if len(message.To) == 0 {
		return errors.New("mail: 收件人不能为空")
	}
	return c.transport.send(ctx, message.To, message.Subject, message.Text)
}

// SendAlert delivers an operational alert to the configured alert recipients.
func (c *Client) SendAlert(ctx context.Context, subject, body string) error {
	if len(c.recipients) == 0 {
		return errors.New("mail: 没有配置告警收件人")
	}
	return c.Send(ctx, Message{To: c.recipients, Subject: subject, Text: body})
}

// SendVerification sends the account verification link.
func (c *Client) SendVerification(ctx context.Context, to, link string) error {
	return c.sendTemplate(ctx, "verification.txt", to, "验证你的 Atrium 账号", map[string]string{"Link": link})
}

// SendPasswordReset sends the password reset link.
func (c *Client) SendPasswordReset(ctx context.Context, to, link string) error {
	return c.sendTemplate(ctx, "password_reset.txt", to, "重置你的 Atrium 密码", map[string]string{"Link": link})
}

func (c *Client) sendTemplate(ctx context.Context, name, to, subject string, data any) error {
	var body bytes.Buffer
	if err := c.templates.ExecuteTemplate(&body, name, data); err != nil {
		return err
	}
	return c.Send(ctx, Message{To: []string{to}, Subject: subject, Text: body.String()})
}
