// Package alert delivers security notifications.
package alert

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

// Mailer sends plain-text alert messages over SMTP.
type Mailer struct {
	host       string
	port       int
	mode       string
	username   string
	password   string
	from       string
	recipients []string
	timeout    time.Duration
}

// NewMailer validates the SMTP configuration. An unset host disables the channel and returns nil.
func NewMailer(cfg config.SMTPConfig) (*Mailer, error) {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil, nil
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, errors.New("alert: SMTP 端口无效")
	}
	if cfg.From == "" {
		return nil, errors.New("alert: ATRIUM_SMTP_FROM 不能为空")
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return nil, fmt.Errorf("alert: SMTP 发件人无效：%w", err)
	}
	for _, recipient := range cfg.Recipients {
		if _, err := mail.ParseAddress(recipient); err != nil {
			return nil, fmt.Errorf("alert: SMTP 收件人无效：%w", err)
		}
	}
	switch cfg.Mode {
	case "plain":
		if cfg.Username != "" {
			return nil, errors.New("alert: 明文 SMTP 不允许携带用户名")
		}
	case "starttls", "tls":
	default:
		return nil, errors.New("alert: ATRIUM_SMTP_TLS 必须是 starttls、tls 或 plain")
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	return &Mailer{
		host: cfg.Host, port: cfg.Port, mode: cfg.Mode, username: cfg.Username, password: cfg.Password,
		from: cfg.From, recipients: cfg.Recipients, timeout: timeout,
	}, nil
}

// Send delivers one plain-text message to every configured alert recipient.
func (m *Mailer) Send(ctx context.Context, subject, body string) error {
	if len(m.recipients) == 0 {
		return errors.New("alert: 没有配置收件人")
	}
	return m.SendTo(ctx, m.recipients, subject, body)
}

// SendTo delivers one plain-text message to explicit recipients.
func (m *Mailer) SendTo(ctx context.Context, recipients []string, subject, body string) error {
	if len(recipients) == 0 {
		return errors.New("alert: 收件人不能为空")
	}
	address := net.JoinHostPort(m.host, fmt.Sprintf("%d", m.port))
	dialer := &net.Dialer{Timeout: m.timeout}
	var connection net.Conn
	var err error
	if m.mode == "tls" {
		connection, err = tls.DialWithDialer(dialer, "tcp", address, &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12})
	} else {
		connection, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return fmt.Errorf("alert: SMTP 连接失败：%w", err)
	}
	_ = connection.SetDeadline(time.Now().Add(m.timeout))
	client, err := smtp.NewClient(connection, m.host)
	if err != nil {
		connection.Close()
		return fmt.Errorf("alert: SMTP 握手失败：%w", err)
	}
	defer client.Close()
	if m.mode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("alert: SMTP 服务不支持 STARTTLS")
		}
		if err := client.StartTLS(&tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("alert: SMTP STARTTLS 失败：%w", err)
		}
	}
	if m.username != "" {
		auth := smtp.PlainAuth("", m.username, m.password, m.host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("alert: SMTP 认证失败：%w", err)
		}
	}
	if err := client.Mail(m.from); err != nil {
		return fmt.Errorf("alert: SMTP MAIL FROM 失败：%w", err)
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("alert: SMTP RCPT TO 失败：%w", err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("alert: SMTP DATA 失败：%w", err)
	}
	message := buildMessage(m.from, recipients, sanitizeHeader(subject), body)
	if _, err := writer.Write([]byte(message)); err != nil {
		writer.Close()
		return fmt.Errorf("alert: SMTP 写入失败：%w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("alert: SMTP 发送失败：%w", err)
	}
	return nil
}

func buildMessage(from string, recipients []string, subject, body string) string {
	headers := []string{
		"From: " + from,
		"To: " + strings.Join(recipients, ", "),
		"Subject: " + mime.QEncoding.Encode("utf-8", subject),
		"Date: " + time.Now().UTC().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: 8bit",
	}
	return strings.Join(headers, "\r\n") + "\r\n\r\n" + body + "\r\n"
}

func sanitizeHeader(value string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(value)
}
