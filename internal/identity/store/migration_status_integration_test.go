//go:build integration

package store_test

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/atrium-platform/atrium/migrations"
)

func TestMigrationStatusReportsCurrentAndDrift(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	status, err := st.MigrationStatus(ctx, migrations.For(st.Dialect()))
	if err != nil {
		t.Fatal(err)
	}
	if !status.SchemaInitialized {
		t.Fatal("schema_migration was not reported as initialized")
	}
	if !status.UpToDate || len(status.Pending) != 0 || len(status.Drifted) != 0 {
		t.Fatalf("status = %#v", status)
	}
	applied := len(status.Applied)

	body, err := fs.ReadFile(migrations.For(st.Dialect()), status.CurrentVersion)
	if err != nil {
		t.Fatal(err)
	}
	drifted := fstest.MapFS{status.CurrentVersion: &fstest.MapFile{Data: append(body, []byte("\n-- drift\n")...)}}
	status, err = st.MigrationStatus(ctx, drifted)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Drifted) != 1 || status.Drifted[0] != status.CurrentVersion {
		t.Fatalf("drift status = %#v", status)
	}
	if len(status.Unknown) != applied-1 {
		t.Fatalf("unknown status = %#v", status)
	}
}
