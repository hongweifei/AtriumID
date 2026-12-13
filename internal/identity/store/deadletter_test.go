package store

import "testing"

func TestRewindCursor(t *testing.T) {
	tests := []struct {
		current, eventSeq, want int64
	}{
		{10, 12, 10}, // consumer has not reached the event yet: never move forward
		{12, 12, 11}, // event is next: rewind one step
		{20, 12, 11}, // consumer moved past it: rewind to just before the event
		{0, 1, 0},
	}
	for _, test := range tests {
		if got := RewindCursor(test.current, test.eventSeq); got != test.want {
			t.Fatalf("RewindCursor(%d, %d) = %d, want %d", test.current, test.eventSeq, got, test.want)
		}
	}
}
