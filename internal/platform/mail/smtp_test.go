package mail

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

func TestClientSendsPlainMessage(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		reader := bufio.NewReader(connection)
		write := func(value string) { _, _ = connection.Write([]byte(value + "\r\n")) }
		write("220 test")
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			command := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(command, "EHLO"), strings.HasPrefix(command, "HELO"):
				write("250 test")
			case strings.HasPrefix(command, "MAIL FROM"), strings.HasPrefix(command, "RCPT TO"), strings.HasPrefix(command, "RSET"):
				write("250 ok")
			case command == "DATA":
				write("354 go ahead")
				var message strings.Builder
				for {
					dataLine, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if dataLine == ".\r\n" {
						break
					}
					message.WriteString(dataLine)
				}
				write("250 queued")
				received <- message.String()
			case command == "QUIT":
				write("221 bye")
				return
			default:
				write("250 ok")
			}
		}
	}()
	client, err := New(config.SMTPConfig{
		Host: host, Port: port, Mode: "plain", From: "atrium@example.test",
		Recipients: []string{"ops@example.test"}, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SendAlert(context.Background(), "zh-CN", Alert{Kind: "brute_force", Account: "alice", Detail: "账号 alice 触发阈值"}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-received:
		for _, expected := range []string{"To: ops@example.test", "Subject: =?utf-8?", "账号 alice 触发阈值"} {
			if !strings.Contains(message, expected) {
				t.Fatalf("message missing %q: %s", expected, message)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SMTP message not received")
	}
}

func TestClientRejectsPlainCredentials(t *testing.T) {
	_, err := New(config.SMTPConfig{
		Host: "smtp.example.test", Port: 25, Mode: "plain", Username: "user",
		From: "atrium@example.test", Recipients: []string{"ops@example.test"},
	})
	if err == nil {
		t.Fatal("plain mode accepted credentials")
	}
}

func TestAlertEmailLocalizedEnglish(t *testing.T) {
	templates, err := loadTemplates()
	if err != nil {
		t.Fatal(err)
	}
	alert := Alert{
		DetectedAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		Kind:       "brute_force",
		Severity:   "critical",
		Tenant:     "00000000-0000-0000-0000-000000000001",
		Account:    "alice",
		IP:         "203.0.113.9",
		Country:    "CN",
		Count:      5,
		Detail:     "Consecutive authentication failures for one account reached the threshold",
	}
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, "en-US/security_alert.txt", alert); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Type: brute_force", "Severity: critical", "Account: alice", "Source address: 203.0.113.9", "Detail: Consecutive"} {
		if !strings.Contains(body.String(), expected) {
			t.Fatalf("body missing %q: %s", expected, body.String())
		}
	}
	if subject := alertSubject("en-US", "brute_force"); subject != "[Atrium] Security alert: brute_force" {
		t.Fatalf("subject = %q", subject)
	}
}
