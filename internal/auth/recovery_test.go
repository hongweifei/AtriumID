package auth

import (
	"bytes"
	"testing"
)

func TestGenerateRecoveryCodes(t *testing.T) {
	codes, hashes, err := GenerateRecoveryCodes()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(codes) != RecoveryCodeCount || len(hashes) != RecoveryCodeCount {
		t.Fatalf("count = %d/%d", len(codes), len(hashes))
	}
	seen := map[string]struct{}{}
	for index, code := range codes {
		if len(code) != 11 || code[5] != '-' {
			t.Fatalf("code %q has unexpected shape", code)
		}
		if _, ok := seen[code]; ok {
			t.Fatalf("duplicate code %q", code)
		}
		seen[code] = struct{}{}
		normalized := NormalizeRecoveryCode(code)
		if !bytes.Equal(hashes[index], HashRecoveryCode(normalized)) {
			t.Fatalf("hash mismatch for %q", code)
		}
	}
}
