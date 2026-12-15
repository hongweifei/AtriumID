// Package dbtest resolves integration-test database configuration. Local libSQL
// targets are isolated in a unique file under .tmp/libsql-tests at the repository
// root so tests never share state and never write outside the checkout.
package dbtest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

var (
	mu      sync.Mutex
	configs = map[testing.TB]database.Config{}
)

// Config returns the database configuration for the current test. It skips the
// test when ATRIUM_TEST_DATABASE_URL is unset.
func Config(t testing.TB) database.Config {
	t.Helper()
	mu.Lock()
	if cfg, ok := configs[t]; ok {
		mu.Unlock()
		return cfg
	}
	mu.Unlock()

	raw := strings.TrimSpace(os.Getenv("ATRIUM_TEST_DATABASE_URL"))
	if raw == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	token := strings.TrimSpace(os.Getenv("ATRIUM_TEST_DATABASE_AUTH_TOKEN"))
	cfg, err := database.ParseConfig(raw, token)
	if err != nil {
		t.Fatalf("parse ATRIUM_TEST_DATABASE_URL: %v", err)
	}
	if cfg.Dialect == database.DialectLibSQL && cfg.Local() && cfg.LocalPath != ":memory:" {
		root, err := repoRoot()
		if err != nil {
			t.Fatalf("locate repository root: %v", err)
		}
		dir := filepath.Join(root, ".tmp", "libsql-tests")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create libSQL test directory: %v", err)
		}
		name := sanitize(t.Name())
		path := filepath.Join(dir, fmt.Sprintf("%s-%s.db", name, uuid.NewString()[:8]))
		cfg.URL = "file:" + filepath.ToSlash(path)
		cfg.LocalPath = path
		t.Cleanup(func() {
			for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
				_ = os.Remove(path + suffix)
			}
			mu.Lock()
			delete(configs, t)
			mu.Unlock()
		})
	}
	mu.Lock()
	configs[t] = cfg
	mu.Unlock()
	return cfg
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func sanitize(name string) string {
	replacer := strings.NewReplacer("/", "-", "\\", "-", ":", "-", " ", "_", "(", "", ")", "")
	value := replacer.Replace(name)
	if len(value) > 100 {
		value = value[:100]
	}
	if value == "" {
		return "test"
	}
	return value
}
