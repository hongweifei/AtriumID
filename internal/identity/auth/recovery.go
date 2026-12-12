package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"strings"
)

// RecoveryCodeCount is the size of one generated batch.
const RecoveryCodeCount = 10

var recoveryAlphabet = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// GenerateRecoveryCodes returns the display values and their storage hashes.
// Only the hashes are persisted; the plaintext is shown once.
func GenerateRecoveryCodes() ([]string, [][]byte, error) {
	codes := make([]string, RecoveryCodeCount)
	hashes := make([][]byte, RecoveryCodeCount)
	for i := range codes {
		raw := make([]byte, 10)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, fmt.Errorf("auth: recovery entropy: %w", err)
		}
		encoded := recoveryAlphabet.EncodeToString(raw)
		codes[i] = encoded[:5] + "-" + encoded[5:10]
		hashes[i] = HashRecoveryCode(codes[i])
	}
	return codes, hashes, nil
}

// NormalizeRecoveryCode removes formatting and upper-cases the input.
func NormalizeRecoveryCode(code string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
}

// HashRecoveryCode derives the storage hash of a presented code.
func HashRecoveryCode(code string) []byte {
	sum := sha256.Sum256([]byte(NormalizeRecoveryCode(code)))
	return sum[:]
}
