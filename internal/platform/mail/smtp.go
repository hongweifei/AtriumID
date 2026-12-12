package mail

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

type transport struct {
	host     string
	port     int
	mode     string
	username string
	password string
	from     string
	timeout  time.Duration
}

func newTransport(cfg config.SMTPConfig) (*transport, error) {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil, nil
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, errors.New("mail: SMTP 端口无效")
	}
	if cfg.From == "" {
		return nil, errors.New("mail: ATRIUM_SMTP_FROM 不能为空")
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return nil, fmt.Errorf("mail: SMTP 发件人无效：%w", err)
	}
	for _, recipient := range cfg.Recipients {
		if _, err := mail.ParseAddress(recipient); err != nil {
			return nil, fmt.Errorf("mail: SMTP 收件人无效：%w", err)
		}
	}
	switch cfg.Mode {
	case "plain":
		if cfg.Username != "" {
			return nil, errors.New("mail: 明文 SMTP 不允许携带用户名")
		}
	case "starttls", "tls":
	default:
		return nil, errors.New("mail: ATRIUM_SMTP_TLS 必须是 starttls、tls 或 plain")
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	return &transport{
		host: cfg.Host, port: cfg.Port, mode: cfg.Mode, username: cfg.Username, password: cfg.Password,
		from: cfg.From, timeout: timeout,
	}, nil
}

func (t *transport) send(ctx context.Context, recipients []string, subject, body string) error {
	address := net.JoinHostPort(t.host, fmt.Sprintf("%d", t.port))
	dialer := &net.Dialer{Timeout: t.timeout}
	var connection net.Conn
	var err error
	if t.mode == "tls" {
		connection, err = tls.DialWithDialer(dialer, "tcp", address, &tls.Config{ServerName: t.host, MinVersion: tls.VersionTLS12})
	} else {
		connection, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return fmt.Errorf("mail: SMTP 连接失败：%w", err)
	}
	_ = connection.SetDeadline(time.Now().Add(t.timeout))
	client, err := smtp.NewClient(connection, t.host)
	if err != nil {
		_ = connection.Close()
		return fmt.Errorf("mail: SMTP 握手失败：%w", err)
	}
	defer client.Close()
	if t.mode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("mail: SMTP 服务不支持 STARTTLS")
		}
		if err := client.StartTLS(&tls.Config{ServerName: t.host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("mail: SMTP STARTTLS 失败：%w", err)
		}
	}
	if t.username != "" {
		if err := client.Auth(smtp.PlainAuth("", t.username, t.password, t.host)); err != nil {
			return fmt.Errorf("mail: SMTP 认证失败：%w", err)
		}
	}
	if err := client.Mail(t.from); err != nil {
		return fmt.Errorf("mail: SMTP MAIL FROM 失败：%w", err)
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("mail: SMTP RCPT TO 失败：%w", err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("mail: SMTP DATA 失败：%w", err)
	}
	if _, err := writer.Write([]byte(buildMessage(t.from, recipients, sanitizeHeader(subject), body))); err != nil {
		_ = writer.Close()
		return fmt.Errorf("mail: SMTP 写入失败：%w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("mail: SMTP 发送失败：%w", err)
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
