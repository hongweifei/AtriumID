package setup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func setupRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func TestLocalLibSQLTestAndEnsureDatabase(t *testing.T) {
	path := filepath.Join(setupRepoRoot(t), ".tmp", "setup-db-tests", uuid.NewString()+".db")
	t.Cleanup(func() {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(path + suffix)
		}
	})
	url := "file:" + filepath.ToSlash(path)
	if err := EnsureDatabase(context.Background(), url, ""); err != nil {
		t.Fatalf("ensure local libSQL: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database file was not created: %v", err)
	}
	version, err := TestDatabase(context.Background(), url, "")
	if err != nil {
		t.Fatalf("test local libSQL: %v", err)
	}
	if !strings.HasPrefix(version, "libSQL ") {
		t.Fatalf("version = %q, want libSQL prefix", version)
	}
}

func TestRemoteLibSQLRequiresToken(t *testing.T) {
	if _, err := TestDatabase(context.Background(), "libsql://example.turso.io", ""); err == nil || !strings.Contains(err.Error(), "访问令牌") {
		t.Fatalf("missing token error = %v", err)
	}
	if err := EnsureDatabase(context.Background(), "libsql://example.turso.io", ""); err == nil || !strings.Contains(err.Error(), "访问令牌") {
		t.Fatalf("missing token ensure error = %v", err)
	}
}

func TestAnswersAcceptLibSQLTargets(t *testing.T) {
	answers := DefaultAnswersFor(TargetSystemd)
	answers.DatabaseURL = "file:.tmp/atrium.db"
	answers.DatabaseAuthToken = ""
	if problems := answers.Validate(); hasField(problems, "database_url") {
		t.Fatalf("local libSQL URL rejected: %+v", problems)
	}
	answers.DatabaseURL = "libsql://example.turso.io"
	answers.DatabaseAuthToken = "token-value"
	if problems := answers.Validate(); hasField(problems, "database_url") {
		t.Fatalf("remote libSQL URL rejected: %+v", problems)
	}
	answers.DatabaseAuthToken = ""
	if problems := answers.Validate(); !hasField(problems, "database_url") {
		t.Fatalf("remote libSQL without token accepted: %+v", problems)
	}
	if problems := answers.Validate(); !strings.Contains(fieldMessage(problems, "database_url"), "访问令牌") {
		t.Fatalf("missing token message = %+v", problems)
	}
}

func hasField(problems []FieldError, field string) bool {
	for _, problem := range problems {
		if problem.Field == field {
			return true
		}
	}
	return false
}

func fieldMessage(problems []FieldError, field string) string {
	for _, problem := range problems {
		if problem.Field == field {
			return problem.Message
		}
	}
	return ""
}
