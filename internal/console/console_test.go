package console

import "testing"

func TestNewParsesTemplatesAndAssets(t *testing.T) {
	renderer, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if renderer.templates == nil || renderer.assets == nil {
		t.Fatal("renderer incomplete")
	}
}

func TestLabels(t *testing.T) {
	if got := triggerName("sensitive_operation"); got != "敏感操作" {
		t.Fatalf("trigger label = %q", got)
	}
	if got := policyName("forbidden"); got != "禁止加密" {
		t.Fatalf("policy label = %q", got)
	}
}
