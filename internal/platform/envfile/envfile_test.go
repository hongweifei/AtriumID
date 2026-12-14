package envfile

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestApplyKeepsProcessOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.env")
	content := "ATRIUM_TEST_FILE_VALUE=\"from-file\"\nATRIUM_TEST_OVERRIDE=\"from-file\"\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATRIUM_TEST_OVERRIDE", "from-process")
	if err := Apply(path); err != nil {
		t.Fatal(err)
	}
	if value := os.Getenv("ATRIUM_TEST_FILE_VALUE"); value != "from-file" {
		t.Fatalf("file value not applied: %q", value)
	}
	if value := os.Getenv("ATRIUM_TEST_OVERRIDE"); value != "from-process" {
		t.Fatalf("process override lost: %q", value)
	}
}

func TestMergeQuotesAndPreserves(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.env")
	if err := os.WriteFile(path, []byte("# keep\nA=\"1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Merge(path, map[string]string{"B": "two words", "A": "changed"}); err != nil {
		t.Fatal(err)
	}
	values, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if values["A"] != "changed" || values["B"] != "two words" {
		t.Fatalf("unexpected values: %+v", values)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "# keep\nA='changed'\nB='two words'\n" {
		t.Fatalf("unexpected content: %q", data)
	}
}

func TestReadUnescapesWindowsPaths(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.env")
	content := "ATRIUM_TLS_CERT_FILE=\"C:\\\\ProgramData\\\\Atrium\\\\tls.crt\"\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	values, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if values["ATRIUM_TLS_CERT_FILE"] != `C:\ProgramData\Atrium\tls.crt` {
		t.Fatalf("unexpected value: %q", values["ATRIUM_TLS_CERT_FILE"])
	}
}

func TestQuoteRoundTripsThroughRead(t *testing.T) {
	cases := map[string]string{
		"ATRIUM_DOLLAR":      "cost$5",
		"ATRIUM_COMMAND":     "a$(id)b",
		"ATRIUM_BACKTICK":    "a`id`b",
		"ATRIUM_SINGLE":      "it's fine",
		"ATRIUM_DOUBLE":      `say "hi"`,
		"ATRIUM_BACKSLASH":   `C:\ProgramData\Atrium\tls.crt`,
		"ATRIUM_HASH":        "a # b",
		"ATRIUM_SPACES":      "  padded  ",
		"ATRIUM_UNICODE":     "密码-🔐-é",
		"ATRIUM_EMPTY":       "",
		"ATRIUM_MIXED":       `$HOME ${USER} "x" \ 'y' #z !history`,
		"ATRIUM_NEWLINE":     "first\nsecond",
		"ATRIUM_TRAILINGMIX": `ends with backslash\`,
	}
	var content strings.Builder
	for key, value := range cases {
		content.WriteString(key + "=" + Quote(value) + "\n")
	}
	path := filepath.Join(t.TempDir(), "test.env")
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	values, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range cases {
		if got := values[key]; got != want {
			t.Fatalf("%s: got %q, want %q", key, got, want)
		}
	}
}

func TestMergeRoundTripsShellActiveValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.env")
	updates := map[string]string{
		"ATRIUM_TOKEN": `a$(id)b$HOME` + "`date`" + ` "double" \ #`,
	}
	if err := Merge(path, updates); err != nil {
		t.Fatal(err)
	}
	values, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if values["ATRIUM_TOKEN"] != updates["ATRIUM_TOKEN"] {
		t.Fatalf("round trip = %q", values["ATRIUM_TOKEN"])
	}
}

// TestMergeAcceptsComposeSafeValues covers values whose single-quoted encoding
// is literal for both Docker Compose and Bash: only $, backticks, command
// substitution, spaces, Unicode, #, double quotes and inner backslashes.
func TestMergeAcceptsComposeSafeValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.env")
	updates := map[string]string{
		"ATRIUM_DOLLAR":    "cost$5 ${HOME}",
		"ATRIUM_COMMAND":   "a$(id)b",
		"ATRIUM_BACKTICK":  "a`id`b",
		"ATRIUM_SPACES":    "  two words  ",
		"ATRIUM_UNICODE":   "密码-🔐-é",
		"ATRIUM_HASH":      "a # b",
		"ATRIUM_DOUBLE":    `say "hi" and "bye"`,
		"ATRIUM_BACKSLASH": `C:\ProgramData\Atrium\tls.crt`,
		"ATRIUM_INNER_MIX": `$HOME "x" \ #z !history`,
		"ATRIUM_EMPTY":     "",
	}
	if err := Merge(path, updates); err != nil {
		t.Fatal(err)
	}
	values, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range updates {
		if got := values[key]; got != want {
			t.Fatalf("%s: got %q, want %q", key, got, want)
		}
	}
	assertBashRoundTrip(t, path, updates)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if !strings.HasPrefix(line, "ATRIUM_") {
			continue
		}
		_, quoted, _ := strings.Cut(line, "=")
		if !strings.HasPrefix(quoted, "'") || !strings.HasSuffix(quoted, "'") {
			t.Fatalf("value not single-quoted: %q", line)
		}
	}
}

// TestMergeRejectsUnsafeValues pins the fail-fast contract: no encoding is
// readable by both Docker Compose and Bash for these characters, so Merge
// refuses them instead of writing a file Compose cannot parse.
func TestMergeRejectsUnsafeValues(t *testing.T) {
	cases := []struct {
		name   string
		value  string
		reason string
	}{
		{"single quote", "O'Brien", "single quote"},
		{"trailing backslash", `ends with backslash\`, "trailing backslash"},
		{"lone backslash", `\`, "trailing backslash"},
		{"newline", "a\nb", "line break"},
		{"carriage return", "a\rb", "line break"},
		{"nul", "a\x00b", "NUL byte"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.env")
			err := Merge(path, map[string]string{"ATRIUM_BAD": tc.value})
			if err == nil {
				t.Fatalf("value %q accepted", tc.value)
			}
			message := err.Error()
			if !strings.Contains(message, "ATRIUM_BAD") || !strings.Contains(message, tc.reason) {
				t.Fatalf("unclear error: %v", err)
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("Merge wrote the file despite rejecting the value")
			}
		})
	}
}

func TestMergeRejectionLeavesExistingFileUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.env")
	original := "A='1'\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Merge(path, map[string]string{"A": "it's", "B": "new"}); err == nil {
		t.Fatal("unsafe value accepted")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("file modified: %q", data)
	}
}

func TestMergeRejectsLineBreaks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.env")
	for _, value := range []string{"a\nb", "a\rb", "a\x00b"} {
		if err := Merge(path, map[string]string{"ATRIUM_BAD": value}); err == nil {
			t.Fatalf("value %q accepted", value)
		}
	}
}

// assertBashRoundTrip sources path in Bash and checks every value survives
// unchanged.
func assertBashRoundTrip(t *testing.T, path string, want map[string]string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	keys := make([]string, 0, len(want))
	for key := range want {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	script := `set -a; . "$1"; shift; for key in "$@"; do printf '%s=%s\n' "$key" "${!key}"; done`
	args := append([]string{"-c", script, "bash", filepath.ToSlash(path)}, keys...)
	output, err := exec.Command(bash, args...).Output()
	if err != nil {
		t.Fatalf("bash source failed: %v", err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			got[key] = value
		}
	}
	for _, key := range keys {
		if got[key] != want[key] {
			t.Fatalf("%s: sourced %q, want %q", key, got[key], want[key])
		}
	}
}

func TestQuoteIsSafeWhenSourcedByBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	value := "a$(printf pwned)b `printf pwned` $HOME ${USER} \"double\" 'single' \\ #hash !bang\nsecond line"
	path := filepath.Join(t.TempDir(), "test.env")
	content := "ATRIUM_SHELL_TEST=" + Quote(value) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `set -a; . "$1"; printf '%s' "$ATRIUM_SHELL_TEST"`
	command := exec.Command(bash, "-c", script, "bash", filepath.ToSlash(path))
	output, err := command.Output()
	if err != nil {
		t.Fatalf("bash source failed: %v", err)
	}
	if string(output) != value {
		t.Fatalf("sourced value = %q, want %q", output, value)
	}
}
