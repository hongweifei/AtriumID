package store

import "testing"

func TestPlanDeadLetterReplayOrdersAndDeduplicates(t *testing.T) {
	dead := []MatrixDeadLetter{
		{ID: 2, EventSeq: 20},
		{ID: 1, EventSeq: 12},
		{ID: 3, EventSeq: 12},
		{ID: 1, EventSeq: 12},
	}
	plan := PlanDeadLetterReplay(dead, 25)
	if plan.MinEventSeq != 12 || plan.Target != 11 {
		t.Fatalf("plan boundary = %+v", plan)
	}
	want := []int64{1, 3, 2}
	if len(plan.IDs) != len(want) {
		t.Fatalf("ids = %v, want %v", plan.IDs, want)
	}
	for index := range want {
		if plan.IDs[index] != want[index] {
			t.Fatalf("ids = %v, want %v", plan.IDs, want)
		}
	}
}

func TestPlanDeadLetterReplayNeverMovesForward(t *testing.T) {
	dead := []MatrixDeadLetter{{ID: 5, EventSeq: 30}}
	plan := PlanDeadLetterReplay(dead, 10)
	if plan.Target != 10 {
		t.Fatalf("target = %d, cursor must not move forward", plan.Target)
	}
	empty := PlanDeadLetterReplay(nil, 10)
	if empty.Target != 10 || len(empty.IDs) != 0 {
		t.Fatalf("empty plan = %+v", empty)
	}
}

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
