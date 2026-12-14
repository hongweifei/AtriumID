package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultDataDirIsDataUnderWorkingDirectory(t *testing.T) {
	t.Setenv("ATRIUM_DATA_DIR", "")
	working, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := DefaultDataDir()
	if err != nil {
		t.Fatalf("default data dir: %v", err)
	}
	if dir != filepath.Join(working, "data") {
		t.Fatalf("default data dir = %q, want %q", dir, filepath.Join(working, "data"))
	}
}

func TestDataDirDefaultsToDataUnderBase(t *testing.T) {
	t.Setenv("ATRIUM_DATA_DIR", "")
	base := t.TempDir()
	dir, err := DataDir(base)
	if err != nil {
		t.Fatalf("data dir: %v", err)
	}
	if dir != filepath.Join(base, "data") {
		t.Fatalf("data dir = %q, want %q", dir, filepath.Join(base, "data"))
	}
}

func TestDataDirHonorsAbsoluteOverride(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom")
	t.Setenv("ATRIUM_DATA_DIR", custom)
	dir, err := DataDir(t.TempDir())
	if err != nil {
		t.Fatalf("data dir: %v", err)
	}
	if dir != custom {
		t.Fatalf("data dir = %q, want %q", dir, custom)
	}
}

func TestDataDirResolvesRelativeOverrideAgainstBase(t *testing.T) {
	base := t.TempDir()
	t.Setenv("ATRIUM_DATA_DIR", "custom")
	dir, err := DataDir(base)
	if err != nil {
		t.Fatalf("data dir: %v", err)
	}
	if dir != filepath.Join(base, "custom") {
		t.Fatalf("data dir = %q, want %q", dir, filepath.Join(base, "custom"))
	}
}
