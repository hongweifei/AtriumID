package audit

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func record(id string, minute int) Record {
	return Record{
		ID:         id,
		OccurredAt: time.Date(2026, 1, 2, 3, minute, 0, 0, time.UTC),
		TenantID:   "tenant",
		ActorType:  "user",
		ActorID:    "actor",
		Action:     "auth.login.success",
		TargetType: "session",
		TargetID:   "session",
		Outcome:    "success",
		SourceIP:   "203.0.113.9",
		RequestID:  "req",
		Detail:     json.RawMessage(`{"amr":["pwd","otp"]}`),
	}
}

func buildChain(t *testing.T, count int) []Entry {
	t.Helper()
	entries := make([]Entry, 0, count)
	prev := GenesisHash[:]
	for i := 0; i < count; i++ {
		r := record(string(rune('a'+i)), i)
		hash := Hash(prev, r)
		entries = append(entries, Entry{Record: r, Seq: int64(i + 1), PrevHash: prev, Hash: hash})
		prev = hash
	}
	return entries
}

func TestVerifyAcceptsIntactChain(t *testing.T) {
	entries := buildChain(t, 5)
	if err := Verify(entries); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestVerifyDetectsTamperedDetail(t *testing.T) {
	entries := buildChain(t, 3)
	entries[1].Detail = json.RawMessage(`{"amr":["pwd"]}`)
	if err := Verify(entries); !errors.Is(err, ErrChainBroken) {
		t.Fatalf("error = %v, want ErrChainBroken", err)
	}
}

func TestVerifyDetectsReordering(t *testing.T) {
	entries := buildChain(t, 3)
	entries[0], entries[1] = entries[1], entries[0]
	if err := Verify(entries); !errors.Is(err, ErrChainBroken) {
		t.Fatalf("error = %v, want ErrChainBroken", err)
	}
}

func TestHashIsFieldBoundarySafe(t *testing.T) {
	left := record("ab", 0)
	left.Action = "c"
	right := record("a", 0)
	right.Action = "bc"
	if string(Hash(GenesisHash[:], left)) == string(Hash(GenesisHash[:], right)) {
		t.Fatal("hashes collided across field boundaries")
	}
}
