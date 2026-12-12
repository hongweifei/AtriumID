package auth

import (
	"bufio"
	"context"
	"crypto/sha1"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HIBPClient queries the Have I Been Pwned range API using k-anonymity: the server never
// receives the password or its full digest, only the first five hexadecimal characters.
type HIBPClient struct {
	http    *http.Client
	baseURL string
}

// NewHIBPClient builds a client with a bounded timeout.
func NewHIBPClient(timeout time.Duration) *HIBPClient {
	return &HIBPClient{
		http:    &http.Client{Timeout: timeout},
		baseURL: "https://api.pwnedpasswords.com/range/",
	}
}

// Breached reports whether the password hash suffix is present in the corpus.
func (c *HIBPClient) Breached(ctx context.Context, password string) (bool, error) {
	digest := strings.ToUpper(sha1Hex(password))
	prefix, suffix := digest[:5], digest[5:]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+prefix, nil)
	if err != nil {
		return false, fmt.Errorf("auth: breach request: %w", err)
	}
	req.Header.Set("Add-Padding", "true")
	req.Header.Set("User-Agent", "atrium-identity")
	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("auth: breach query: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("auth: breach query status %d", resp.StatusCode)
	}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		if strings.EqualFold(line[:colon], suffix) {
			count, err := strconv.Atoi(strings.TrimSpace(line[colon+1:]))
			if err != nil {
				return true, nil
			}
			return count > 0, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return false, fmt.Errorf("auth: breach stream: %w", err)
	}
	return false, nil
}

func sha1Hex(value string) string {
	sum := sha1.Sum([]byte(value))
	return hexEncode(sum[:])
}

func hexEncode(raw []byte) string {
	const alphabet = "0123456789abcdef"
	out := make([]byte, len(raw)*2)
	for i, b := range raw {
		out[i*2] = alphabet[b>>4]
		out[i*2+1] = alphabet[b&0x0f]
	}
	return string(out)
}
