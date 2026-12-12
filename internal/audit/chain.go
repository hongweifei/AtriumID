// Package audit defines the tamper-evident structure of the audit trail.
package audit

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// GenesisHash is the predecessor of the first record.
var GenesisHash = sha256.Sum256([]byte("atrium.audit.genesis"))

// ErrChainBroken reports an inconsistency in the hash chain.
var ErrChainBroken = errors.New("audit: hash chain is broken")

// Record is the immutable payload covered by the chain hash.
type Record struct {
	ID         string
	OccurredAt time.Time
	TenantID   string
	ActorType  string
	ActorID    string
	Action     string
	TargetType string
	TargetID   string
	Outcome    string
	SourceIP   string
	RequestID  string
	Detail     json.RawMessage
}

// Entry pairs a record with its chain position and hash.
type Entry struct {
	Record
	Seq      int64
	PrevHash []byte
	Hash     []byte
}

func writeField(h interface{ Write([]byte) (int, error) }, value []byte) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(value)))
	_, _ = h.Write(size[:])
	_, _ = h.Write(value)
}

// Hash computes the chain hash of a record given its predecessor hash.
// Fields are length-prefixed so that concatenation cannot be forged by shifting bytes.
func Hash(prev []byte, r Record) []byte {
	h := sha256.New()
	writeField(h, prev)
	writeField(h, []byte(r.ID))
	writeField(h, []byte(r.OccurredAt.UTC().Format(time.RFC3339Nano)))
	writeField(h, []byte(r.TenantID))
	writeField(h, []byte(r.ActorType))
	writeField(h, []byte(r.ActorID))
	writeField(h, []byte(r.Action))
	writeField(h, []byte(r.TargetType))
	writeField(h, []byte(r.TargetID))
	writeField(h, []byte(r.Outcome))
	writeField(h, []byte(r.SourceIP))
	writeField(h, []byte(r.RequestID))
	detail := r.Detail
	if len(detail) == 0 {
		detail = []byte("{}")
	}
	writeField(h, detail)
	return h.Sum(nil)
}

// Verify walks entries from the genesis record.
func Verify(entries []Entry) error {
	return VerifyFrom(entries, GenesisHash[:])
}

// VerifyFrom walks entries in sequence order and confirms each hash links to prevHash.
func VerifyFrom(entries []Entry, prevHash []byte) error {
	prev := prevHash
	for _, e := range entries {
		if !equal(prev, e.PrevHash) {
			return fmt.Errorf("%w: entry %d prev hash mismatch", ErrChainBroken, e.Seq)
		}
		if !equal(Hash(e.PrevHash, e.Record), e.Hash) {
			return fmt.Errorf("%w: entry %d content hash mismatch", ErrChainBroken, e.Seq)
		}
		prev = e.Hash
	}
	return nil
}

func equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
