package httpapi

import (
	"fmt"
	"strings"
)

// normalizeAccountName trims a username and enforces the limits shared by every
// surface that writes one (SCIM, the console and registration). attribute names
// the field in the returned message.
func normalizeAccountName(raw, attribute string) (string, error) {
	username := strings.TrimSpace(raw)
	if username == "" {
		return "", fmt.Errorf("%s 不能为空", attribute)
	}
	if len(username) > 255 {
		return "", fmt.Errorf("%s 过长", attribute)
	}
	for _, character := range username {
		if character < 0x20 || character == 0x7f {
			return "", fmt.Errorf("%s 含有控制字符", attribute)
		}
	}
	return username, nil
}

// normalizeAccountEmail trims an address and rejects values that cannot be a
// mailbox: empty, longer than the address limit, or containing whitespace.
func normalizeAccountEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if email == "" {
		return "", fmt.Errorf("邮箱不能为空")
	}
	if len(email) > 320 || strings.ContainsAny(email, " \t\r\n") {
		return "", fmt.Errorf("邮箱格式无效")
	}
	return email, nil
}
