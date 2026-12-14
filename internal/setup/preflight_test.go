package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupCheck(report Report, key string) *Check {
	for index := range report.Checks {
		if report.Checks[index].Key == key {
			return &report.Checks[index]
		}
	}
	return nil
}

func TestRunSetupPreflightReadyWithWritableDirectories(t *testing.T) {
	root := t.TempDir()
	report := RunSetupPreflight(filepath.Join(root, "data"), root, filepath.Join(root, "config", "atrium.env"))
	if !report.OK {
		t.Fatalf("report.OK = false: %+v", report.Checks)
	}
	for _, key := range []string{"config_dir", "data_dir"} {
		check := setupCheck(report, key)
		if check == nil {
			t.Fatalf("missing check %q", key)
		}
		if check.Status != "ok" || !check.Required || check.Detail == "" {
			t.Fatalf("%s = %+v, want an explained required pass", key, check)
		}
	}
}

func TestRunSetupPreflightBlocksUnwritableDirectories(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "blocked")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := RunSetupPreflight(filepath.Join(blocker, "data"), root, filepath.Join(blocker, "atrium.env"))
	if report.OK {
		t.Fatalf("report.OK = true with unusable directories: %+v", report.Checks)
	}
	for _, key := range []string{"config_dir", "data_dir"} {
		check := setupCheck(report, key)
		if check == nil {
			t.Fatalf("missing check %q", key)
		}
		if check.Status != "fail" || !check.Required {
			t.Fatalf("%s = %+v, want a required failure", key, check)
		}
		if !strings.Contains(check.Detail, "不可写") {
			t.Fatalf("%s detail = %q, want the reason", key, check.Detail)
		}
	}
}
