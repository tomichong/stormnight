package domain

import "testing"

func TestParseID(t *testing.T) {
	for _, size := range []int{0, 1, 15, 17, 32} {
		if _, err := ParseID(make([]byte, size)); err == nil {
			t.Fatal("invalid UUID length accepted")
		}
	}
	if _, err := ParseID(make([]byte, 16)); err != nil {
		t.Fatal("a 16-byte UUID must pass syntax validation; existence is checked separately")
	}
	b := make([]byte, 16)
	b[0] = 1
	id, err := ParseID(b)
	if err != nil || id[0] != 1 {
		t.Fatal("valid raw UUID rejected")
	}
}
