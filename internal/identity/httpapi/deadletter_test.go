package httpapi

import "testing"

func TestNormalizeDeadLetterIDs(t *testing.T) {
	ids, err := normalizeDeadLetterIDs([]int64{3, 1, 2})
	if err != nil || len(ids) != 3 || ids[0] != 3 || ids[2] != 2 {
		t.Fatalf("ids = %v, %v", ids, err)
	}
	for name, input := range map[string][]int64{
		"empty":     nil,
		"zero":      []int64{0},
		"duplicate": []int64{1, 1},
	} {
		if _, err := normalizeDeadLetterIDs(input); err == nil {
			t.Fatalf("%s ids accepted", name)
		}
	}
	tooMany := make([]int64, 101)
	for index := range tooMany {
		tooMany[index] = int64(index + 1)
	}
	if _, err := normalizeDeadLetterIDs(tooMany); err == nil {
		t.Fatal("oversized batch accepted")
	}
}
