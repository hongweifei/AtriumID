package store

import (
	"testing"
	"time"
)

func TestArchiveCutoff(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if _, enabled := ArchiveCutoff(now, 0); enabled {
		t.Fatal("zero retention must disable pruning")
	}
	if _, enabled := ArchiveCutoff(now, -time.Hour); enabled {
		t.Fatal("negative retention must disable pruning")
	}
	cutoff, enabled := ArchiveCutoff(now, 90*24*time.Hour)
	if !enabled {
		t.Fatal("positive retention must enable pruning")
	}
	want := now.Add(-90 * 24 * time.Hour)
	if !cutoff.Equal(want) {
		t.Fatalf("cutoff = %s, want %s", cutoff, want)
	}
}
