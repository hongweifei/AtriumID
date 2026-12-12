package envfile

import (
	"os"
	"path/filepath"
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
	if string(data) != "# keep\nA=\"changed\"\nB=\"two words\"\n" {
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
