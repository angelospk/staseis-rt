package calendar

import (
	"testing"
	"time"
)

func TestIsGreekHoliday(t *testing.T) {
	day := func(y int, m time.Month, d int) time.Time {
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	for _, c := range []struct {
		date time.Time
		want bool
	}{
		{day(2026, 1, 1), true},   // New Year's Day
		{day(2026, 1, 6), true},   // Epiphany
		{day(2026, 2, 23), true},  // Clean Monday 2026 (Easter is Apr 12)
		{day(2026, 3, 25), true},  // Independence Day
		{day(2026, 4, 10), false}, // Good Friday 2026 (kept as weekday)
		{day(2026, 4, 11), false}, // Holy Saturday 2026 (kept as Saturday)
		{day(2026, 4, 13), true},  // Easter Monday 2026
		{day(2026, 5, 1), true},   // Labour Day
		{day(2026, 6, 1), true},   // Whit Monday 2026
		{day(2026, 8, 15), true},  // Assumption
		{day(2026, 10, 28), true}, // Ohi Day
		{day(2026, 12, 25), true}, // Christmas Day (Friday)
		{day(2026, 12, 26), true}, // Synaxis (Saturday)
		{day(2026, 12, 28), false},
		{day(2027, 1, 6), true}, // Epiphany 2027 (Wednesday)
	} {
		if got := IsGreekHoliday(c.date); got != c.want {
			t.Errorf("IsGreekHoliday(%s) = %v, want %v", c.date.Format("2006-01-02"), got, c.want)
		}
	}
}
