// Package mail delivers transactional and operational email.
package mail

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"io/fs"
	"strings"
	"text/template"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

//go:embed templates/*/*.txt
var templateFiles embed.FS

// Message is one plain-text email.
type Message struct {
	To      []string
	Subject string
	Text    string
}

// Alert is one human-facing security alert email.
type Alert struct {
	DetectedAt time.Time
	Kind       string
	Severity   string
	Tenant     string
	Account    string
	IP         string
	Country    string
	Count      int64
	Detail     string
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
	templates, err := loadTemplates()
	if err != nil {
		return nil, err
	}
	return &Client{transport: transport, templates: templates, recipients: cfg.Recipients}, nil
}

func loadTemplates() (*template.Template, error) {
	templates := template.New("mail")
	err := fs.WalkDir(templateFiles, "templates", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := templateFiles.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = templates.New(strings.TrimPrefix(path, "templates/")).Parse(string(data))
		return err
	})
	if err != nil {
		return nil, err
	}
	return templates, nil
}

// Send delivers one message to explicit recipients.
func (c *Client) Send(ctx context.Context, message Message) error {
	if len(message.To) == 0 {
		return errors.New("mail: 收件人不能为空")
	}
	return c.transport.send(ctx, message.To, message.Subject, message.Text)
}

// SendAlert delivers an operational alert to the configured alert recipients.
func (c *Client) SendAlert(ctx context.Context, locale string, alert Alert) error {
	if len(c.recipients) == 0 {
		return errors.New("mail: 没有配置告警收件人")
	}
	return c.sendTemplate(ctx, locale, "security_alert.txt", c.recipients, alertSubject(locale, alert.Kind), alert)
}

func alertSubject(locale, kind string) string {
	return "[Atrium] " + i18n.NewLocalizer(locale).Tf("安全告警：%s", kind)
}

// SendVerification sends the account verification link in the requested locale.
func (c *Client) SendVerification(ctx context.Context, locale, to, link string) error {
	localizer := i18n.NewLocalizer(locale)
	return c.sendTemplate(ctx, locale, "verification.txt", []string{to}, localizer.T("验证你的 Atrium 账号"), map[string]string{"Link": link})
}

// SendPasswordReset sends the password reset link in the requested locale.
func (c *Client) SendPasswordReset(ctx context.Context, locale, to, link string) error {
	localizer := i18n.NewLocalizer(locale)
	return c.sendTemplate(ctx, locale, "password_reset.txt", []string{to}, localizer.T("重置你的 Atrium 密码"), map[string]string{"Link": link})
}

func (c *Client) sendTemplate(ctx context.Context, locale, name string, to []string, subject string, data any) error {
	var body bytes.Buffer
	if err := c.templates.ExecuteTemplate(&body, locale+"/"+name, data); err != nil {
		body.Reset()
		if fallbackErr := c.templates.ExecuteTemplate(&body, i18n.DefaultLocale+"/"+name, data); fallbackErr != nil {
			return err
		}
	}
	return c.Send(ctx, Message{To: to, Subject: subject, Text: body.String()})
}
