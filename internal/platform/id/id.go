// Package id generates time-ordered identifiers.
package id

import "github.com/google/uuid"

// New returns a UUIDv7 with a millisecond timestamp prefix and a random suffix.
// Primary keys therefore arrive in near-append order, which improves B-tree locality.
func New() uuid.UUID {
	value, err := uuid.NewV7()
	if err != nil {
		panic("id: generate UUIDv7: " + err.Error())
	}
	return value
}
