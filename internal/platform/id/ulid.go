package id

import (
	"crypto/rand"
	"sync"
	"time"
)

const ulidAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	ulidMu         sync.Mutex
	ulidLastMillis uint64
	ulidLastRandom [10]byte
)

// NewULID returns a 26-character Crockford Base32 ULID: a 48-bit millisecond
// timestamp followed by 80 random bits. ULIDs from one process are strictly
// increasing even when several are generated in the same millisecond.
func NewULID() string {
	ulidMu.Lock()
	defer ulidMu.Unlock()
	millis := uint64(time.Now().UnixMilli())
	if millis > ulidLastMillis {
		if _, err := rand.Read(ulidLastRandom[:]); err != nil {
			panic("id: generate ULID random: " + err.Error())
		}
		ulidLastMillis = millis
	} else {
		if !incrementULIDRandom(&ulidLastRandom) {
			ulidLastMillis++
			ulidLastRandom = [10]byte{}
		}
		millis = ulidLastMillis
	}
	return encodeULID(millis, ulidLastRandom)
}

func incrementULIDRandom(random *[10]byte) bool {
	for index := len(random) - 1; index >= 0; index-- {
		random[index]++
		if random[index] != 0 {
			return true
		}
	}
	return false
}

func encodeULID(millis uint64, random [10]byte) string {
	var out [26]byte
	for index := 9; index >= 0; index-- {
		out[index] = ulidAlphabet[millis&0x1f]
		millis >>= 5
	}
	for index := range 16 {
		var value byte
		for bit := range 5 {
			position := index*5 + bit
			value = value<<1 | (random[position/8]>>(7-uint(position%8)))&1
		}
		out[10+index] = ulidAlphabet[value]
	}
	return string(out[:])
}
