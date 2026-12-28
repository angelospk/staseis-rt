// Package calendar classifies local dates into Greek transit day types (weekday, Saturday,
// Sunday/public holiday). Both internal/usual and internal/segspeed share this calendar.
package calendar

import "time"

// IsGreekHoliday reports whether date (midnight UTC calendar date) is a Greek national public
// holiday: the fixed dates and the movable holidays around Orthodox Easter (Clean Monday,
// Easter Monday, Whit Monday). Good Friday and Holy Saturday run special timetables and are
// left as their weekday/Saturday.
func IsGreekHoliday(date time.Time) bool {
	d := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)
	switch [2]int{int(d.Month()), d.Day()} {
	case [2]int{1, 1}, [2]int{1, 6}, [2]int{3, 25}, [2]int{5, 1}, [2]int{8, 15}, [2]int{10, 28},
		[2]int{12, 25}, [2]int{12, 26}:
		return true
	}
	e := OrthodoxEaster(d.Year())
	for _, off := range []int{-48, 1, 50} {
		if e.AddDate(0, 0, off).Equal(d) {
			return true
		}
	}
	return false
}

// OrthodoxEaster is the Gregorian date of Orthodox Easter (Meeus' Julian algorithm, + 13 days:
// valid 1900-2099), midnight UTC.
func OrthodoxEaster(y int) time.Time {
	a, b, c := y%4, y%7, y%19
	d := (19*c + 15) % 30
	e := (2*a + 4*b - d + 34) % 7
	month := (d + e + 114) / 31
	day := (d+e+114)%31 + 1
	return time.Date(y, time.Month(month), day, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 13)
}
