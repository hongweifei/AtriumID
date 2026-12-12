package httpapi

import (
	"testing"

	"github.com/google/uuid"
)

func TestConsoleCSRFBindsSession(t *testing.T) {
	s := &Server{cookieKey: []byte("0123456789abcdef0123456789abcdef")}
	first, second := uuid.New(), uuid.New()
	if !s.verifyConsoleCSRF(first, s.consoleCSRF(first)) {
		t.Fatal("own token rejected")
	}
	if s.verifyConsoleCSRF(first, s.consoleCSRF(second)) {
		t.Fatal("token from another session accepted")
	}
	if s.verifyConsoleCSRF(first, "forged") {
		t.Fatal("forged token accepted")
	}
}
