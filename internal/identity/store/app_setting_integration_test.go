//go:build integration

package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestAppSettingsLifecycle(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	hostKey := "test." + suffix + ".host"
	passwordKey := "test." + suffix + ".password"
	initial, err := st.CountAppSettings(ctx)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if err := st.UpsertAppSettings(ctx, map[string]store.AppSetting{
		hostKey:     {Value: "mail.example.test"},
		passwordKey: {Value: "mail-secret", Secret: true},
	}, "operator-1"); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	count, err := st.CountAppSettings(ctx)
	if err != nil || count != initial+2 {
		t.Fatalf("count after insert = %d err=%v", count, err)
	}
	rows, err := st.ListAppSettings(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if got := rows[hostKey]; got.Value != "mail.example.test" || got.Secret || got.UpdatedBy != "operator-1" || got.UpdatedAt.IsZero() {
		t.Fatalf("host row = %#v", got)
	}
	if got := rows[passwordKey]; got.Value != "mail-secret" || !got.Secret {
		t.Fatalf("password row = %#v", got)
	}
	if err := st.UpsertAppSettings(ctx, map[string]store.AppSetting{
		hostKey: {Value: "mail2.example.test"},
	}, "operator-2"); err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	rows, err = st.ListAppSettings(ctx)
	if err != nil {
		t.Fatalf("list after update: %v", err)
	}
	if got := rows[hostKey]; got.Value != "mail2.example.test" || got.UpdatedBy != "operator-2" {
		t.Fatalf("updated row = %#v", got)
	}
	if got := rows[passwordKey]; got.Value != "mail-secret" {
		t.Fatalf("unsubmitted row changed = %#v", got)
	}
}
