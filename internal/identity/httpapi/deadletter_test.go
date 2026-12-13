package httpapi

import (
	"strings"
	"testing"
)

func TestNormalizeDeadLetterIDs(t *testing.T) {
	ids, err := normalizeDeadLetterIDs([]int64{3, 1, 2}, 100)
	if err != nil || len(ids) != 3 || ids[0] != 3 || ids[2] != 2 {
		t.Fatalf("ids = %v, %v", ids, err)
	}
	for name, input := range map[string][]int64{
		"empty":     nil,
		"zero":      []int64{0},
		"duplicate": []int64{1, 1},
	} {
		if _, err := normalizeDeadLetterIDs(input, 100); err == nil {
			t.Fatalf("%s ids accepted", name)
		}
	}
	for index := 1; index <= 100; index++ {
		toLimit := make([]int64, index)
		for position := range toLimit {
			toLimit[position] = int64(position + 1)
		}
		if _, err := normalizeDeadLetterIDs(toLimit, 100); err != nil {
			t.Fatalf("%d ids rejected under limit: %v", index, err)
		}
	}
	tooMany := make([]int64, 101)
	for index := range tooMany {
		tooMany[index] = int64(index + 1)
	}
	if _, err := normalizeDeadLetterIDs(tooMany, 100); err == nil {
		t.Fatal("oversized batch accepted")
	}
}

func TestNormalizeDeadLetterIDsHonoursConfiguredBound(t *testing.T) {
	ids := []int64{1, 2, 3, 4, 5}
	if _, err := normalizeDeadLetterIDs(ids, 5); err != nil {
		t.Fatalf("exact limit rejected: %v", err)
	}
	if _, err := normalizeDeadLetterIDs(append(ids, 6), 5); err == nil {
		t.Fatal("batch above configured limit accepted")
	}
	_, err := normalizeDeadLetterIDs(append(ids, 6), 3)
	if err == nil || !strings.Contains(err.Error(), "3") {
		t.Fatalf("limit error = %v, want configured value", err)
	}
}

func TestDuplicateDeadLetterIDsAreRejected(t *testing.T) {
	if _, err := normalizeDeadLetterIDs([]int64{7, 7}, 100); err == nil || err.Error() != "死信标识重复" {
		t.Fatalf("duplicate error = %v", err)
	}
}
