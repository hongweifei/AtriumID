package alert

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

func TestMailerSendsPlainMessage(t *testing.T) {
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
	mailer, err := NewMailer(config.SMTPConfig{
		Host: host, Port: port, Mode: "plain", From: "atrium@example.test",
		Recipients: []string{"ops@example.test"}, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mailer.Send(context.Background(), "安全告警：brute_force", "账号 alice 触发阈值"); err != nil {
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

func TestMailerRejectsPlainCredentials(t *testing.T) {
	_, err := NewMailer(config.SMTPConfig{
		Host: "smtp.example.test", Port: 25, Mode: "plain", Username: "user",
		From: "atrium@example.test", Recipients: []string{"ops@example.test"},
	})
	if err == nil {
		t.Fatal("plain mode accepted credentials")
	}
}
