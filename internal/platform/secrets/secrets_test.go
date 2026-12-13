package secrets

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSecretsCommandHelper is a subprocess target, not an ordinary test. The command
// provider re-executes this test binary with -test.run=^TestSecretsCommandHelper$.
func TestSecretsCommandHelper(t *testing.T) {
	payload := os.Getenv("ATRIUM_SECRETS_TEST_HELPER")
	if payload == "" {
		t.Skip("not a provider helper invocation")
	}
	fmt.Print(payload)
	if os.Getenv("ATRIUM_SECRETS_TEST_HELPER_EXIT") != "" {
		os.Exit(1)
	}
	os.Exit(0)
}

func helperCommand() string {
	return `"` + filepath.ToSlash(os.Args[0]) + `" -test.run=^TestSecretsCommandHelper$`
}

func TestEnvProviderKeepsExistingBehavior(t *testing.T) {
	t.Setenv("ATRIUM_FIELD_KEY", "from-env")
	resolver, err := New(Options{Provider: Env})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolver.Get(FieldKey); got != "from-env" {
		t.Fatalf("field key = %q", got)
	}
	if resolver.Provider() != Env {
		t.Fatalf("provider = %q", resolver.Provider())
	}
}

func TestFileProviderOverlaysEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(path, []byte("ATRIUM_FIELD_KEY=from-file\n# comment\njml_secret = \"hello world\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATRIUM_FIELD_KEY", "from-env")
	t.Setenv("ATRIUM_METRICS_TOKEN_SHA256", "env-only")
	resolver, err := New(Options{Provider: File, File: path, StrictPermissions: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolver.Get(FieldKey); got != "from-file" {
		t.Fatalf("field key = %q", got)
	}
	if got := resolver.Get(JMLSecret); got != "hello world" {
		t.Fatalf("jml secret = %q", got)
	}
	if got := resolver.Get(MetricsTokenSHA256); got != "env-only" {
		t.Fatalf("fallback = %q", got)
	}
}

func TestFileProviderExplicitEmptyClearsValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(path, []byte("ATRIUM_JML_SECRET=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATRIUM_JML_SECRET", "from-env")
	resolver, err := New(Options{Provider: File, File: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resolver.Lookup(JMLSecret); ok {
		t.Fatal("explicitly cleared secret fell back to the environment")
	}
}

func TestFileProviderRejectsMalformedAndBroadPermissions(t *testing.T) {
	dir := t.TempDir()
	malformed := filepath.Join(dir, "malformed.env")
	if err := os.WriteFile(malformed, []byte("ATRIUM_FIELD_KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Provider: File, File: malformed}); err == nil {
		t.Fatal("malformed file accepted")
	}
	broad := filepath.Join(dir, "broad.env")
	if err := os.WriteFile(broad, []byte("ATRIUM_FIELD_KEY=value\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if _, err := New(Options{Provider: File, File: broad, StrictPermissions: true}); err == nil {
			t.Fatal("world-readable file accepted in strict mode")
		}
	}
}

func TestCommandProviderReadsAssignments(t *testing.T) {
	t.Setenv("ATRIUM_SECRETS_TEST_HELPER", "ATRIUM_FIELD_KEY=from-command\nATRIUM_SMTP_PASSWORD='pa ss'\n")
	resolver, err := New(Options{Provider: Command, Command: helperCommand()})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolver.Get(FieldKey); got != "from-command" {
		t.Fatalf("field key = %q", got)
	}
	if got := resolver.Get(SMTPPassword); got != "pa ss" {
		t.Fatalf("smtp password = %q", got)
	}
}

func TestCommandProviderReadsJSON(t *testing.T) {
	t.Setenv("ATRIUM_SECRETS_TEST_HELPER", `{"field_key":"json-value","matrix_as_token":"token"}`)
	resolver, err := New(Options{Provider: Command, Command: helperCommand()})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolver.Get(FieldKey); got != "json-value" {
		t.Fatalf("field key = %q", got)
	}
	if got := resolver.Get(MatrixASToken); got != "token" {
		t.Fatalf("matrix token = %q", got)
	}
}

func TestCommandProviderFailureDoesNotLeakOutput(t *testing.T) {
	t.Setenv("ATRIUM_SECRETS_TEST_HELPER", "ATRIUM_FIELD_KEY=super-secret-value")
	t.Setenv("ATRIUM_SECRETS_TEST_HELPER_EXIT", "1")
	_, err := New(Options{Provider: Command, Command: helperCommand()})
	if err == nil {
		t.Fatal("failing provider accepted")
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("error leaks secret: %v", err)
	}
}

func TestUnknownProviderFailsClosed(t *testing.T) {
	if _, err := New(Options{Provider: "kms"}); err == nil {
		t.Fatal("unknown provider accepted")
	}
	if _, err := New(Options{Provider: File}); err == nil {
		t.Fatal("file provider without a path accepted")
	}
	if _, err := New(Options{Provider: Command}); err == nil {
		t.Fatal("command provider without a command accepted")
	}
}

func TestSplitCommandPreservesWindowsPaths(t *testing.T) {
	args, err := splitCommand(`"C:\Program Files\kms.exe" get --name "a b"`)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || args[0] != `C:\Program Files\kms.exe` || args[3] != "a b" {
		t.Fatalf("args = %#v", args)
	}
}
