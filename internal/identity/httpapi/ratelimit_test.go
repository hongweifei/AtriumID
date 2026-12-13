package httpapi

import (
	"strings"
	"testing"
)

func TestRateSubjectNormalizesAndHashes(t *testing.T) {
	subject := rateSubject(" Alice@Example.com ")
	if len(subject) != 64 {
		t.Fatalf("subject length = %d", len(subject))
	}
	if strings.Contains(strings.ToLower(subject), "alice") {
		t.Fatalf("subject retains the raw value: %q", subject)
	}
	if subject != rateSubject("alice@example.com") {
		t.Fatal("equivalent subjects produced different limits")
	}
	if subject == rateSubject("bob@example.com") {
		t.Fatal("distinct subjects share a limit key")
	}
	if rateSubject("") != rateSubject("   ") {
		t.Fatal("blank subjects are not normalized")
	}
}
