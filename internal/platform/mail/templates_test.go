package mail

import (
	"bytes"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

func TestTransactionalTemplatesAreLocalized(t *testing.T) {
	client, err := New(config.SMTPConfig{
		Host: "smtp.example.test", Port: 25, Mode: "starttls", From: "atrium@example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		template string
		expected string
	}{
		{"en-US/verification.txt", "You are creating an Atrium account."},
		{"en-US/password_reset.txt", "You requested a password reset"},
		{"zh-CN/verification.txt", "你正在创建 Atrium 账号"},
	} {
		var body bytes.Buffer
		if err := client.templates.ExecuteTemplate(&body, test.template, map[string]string{"Link": "https://id.example.test/verify"}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(body.Bytes(), []byte(test.expected)) {
			t.Fatalf("%s missing %q: %s", test.template, test.expected, body.String())
		}
	}
}
