package notices

import (
	"testing"
	"time"
)

func TestForNewYearsEve(t *testing.T) {
	day := time.Date(2026, 12, 31, 12, 0, 0, 0, athens)
	got := For(day)
	if len(got) != 2 {
		t.Fatalf("got %d notices, want 2", len(got))
	}
	for _, n := range got {
		if n.CutoffAt != time.Date(2026, 12, 31, 23, 0, 0, 0, athens).Unix() {
			t.Fatalf("bad cutoff %+v", n)
		}
	}
}

func TestForOtherDayEmpty(t *testing.T) {
	if got := For(time.Date(2027, 1, 1, 12, 0, 0, 0, athens)); len(got) != 0 {
		t.Fatalf("got %d notices", len(got))
	}
}
