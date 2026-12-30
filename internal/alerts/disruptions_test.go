package alerts

import (
	"testing"
	"time"
)

func TestLineDisruptions(t *testing.T) {
	now := time.Date(2026, 12, 15, 23, 30, 0, 0, time.UTC) // Dec 16 in Athens
	today, tomorrow, expired, distant := "2026-12-16", "2026-12-17", "2026-12-15", "2026-12-18"
	notice := Item{ID: "oasa:1", Title: "Τροποποίηση γραμμής 154", Lines: []string{"oasa:154"}, Published: now.Add(-time.Hour).Unix(), From: &today, Until: &tomorrow}
	for _, tc := range []struct {
		name string
		age  time.Duration
		edit func(*Item)
		want int
	}{
		{name: "active", want: 1},
		{name: "relocation", edit: func(a *Item) { a.Title = "Μεταφορά της στάσης της γραμμής 154" }, want: 1},
		{name: "detour", edit: func(a *Item) { a.Title = "Παρακάμψη της γραμμής 154" }, want: 1},
		{name: "route change", edit: func(a *Item) { a.Title = "Αλλαγή διαδρομής της γραμμής 154" }, want: 1},
		{name: "route change of", edit: func(a *Item) { a.Title = "ΑΛΛΑΓΗ ΤΗΣ ΔΙΑΔΡΟΜΗΣ ΤΗΣ ΓΡΑΜΜΗΣ 154" }, want: 1},
		{name: "route changes", edit: func(a *Item) { a.Title = "Αλλαγές διαδρομής της γραμμής 154" }, want: 1},
		{name: "stop move", edit: func(a *Item) { a.Title = "Μετακίνηση της στάσης της γραμμής 154" }, want: 1},
		{name: "tomorrow", edit: func(a *Item) { a.From = &tomorrow }, want: 1},
		{name: "stale poll", age: DisruptionFreshness},
		{name: "no lines", edit: func(a *Item) { a.Lines = nil }},
		{name: "missing dates", edit: func(a *Item) { a.From = nil }},
		{name: "expired", edit: func(a *Item) { a.From, a.Until = &expired, &expired }},
		{name: "distant", edit: func(a *Item) { a.From, a.Until = &distant, &distant }},
		{name: "old publication", edit: func(a *Item) { a.Published = now.Add(-49 * time.Hour).Unix() }},
		{name: "unrelated news", edit: func(a *Item) { a.Title = "Νέα γραμμή 154" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := notice
			if tc.edit != nil {
				tc.edit(&item)
			}
			p := &Poller{oasaUpdated: now.Add(-tc.age), oasaCurrent: []Item{item}}
			got := p.LineDisruptions(now)
			if len(got.Notices) != tc.want {
				t.Fatalf("got %+v, want %d notices", got, tc.want)
			}
		})
	}
	p := &Poller{oasa: []Item{notice}, oasaUpdated: now}
	if got := p.LineDisruptions(now); len(got.Notices) != 0 {
		t.Fatalf("retained notice eligible: %+v", got)
	}
}

func TestAmbiguousTrolleyNotices(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, athens)
	for _, tc := range []struct {
		title string
		want  int
	}{
		{"Τροποποίηση της γραμμής 2 του Μετρό", 0},
		{"Διακοπή της γραμμής 1", 0},
		{"ΤΡΟΠΟΠΟΙΗΣΗ ΤΗΣ ΓΡΑΜΜΗΣ 3 ΤΟΥ ΜΕΤΡΟ", 0},
		{"Τροποποίηση της γραμμής 2 τρόλεϊ", 1},
	} {
		item, ok := OASAItem(FeedItem{Title: tc.title, Published: now}, []byte("<article>στις 16.12.2026</article>"),
			func(code string) (string, string, bool) { return "oasa:" + code, "trolley", true }, nil)
		if !ok || len(item.Lines) != 1 || item.From == nil {
			t.Fatalf("bad fixture: %+v", item)
		}
		p := &Poller{oasaUpdated: now, oasaCurrent: []Item{item}}
		if got := len(p.LineDisruptions(now).Notices); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.title, got, tc.want)
		}
	}
}
