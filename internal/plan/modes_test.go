package plan

import (
	"slices"
	"testing"
)

// The rider's modes: a mode left out takes no ride, and another way is found when there is one.
func TestPlanModes(t *testing.T) {
	b := newBuilder()
	a, c := b.stop("a", 0, 0), b.stop("c", 5000, 0)
	b.trip("tram", "t1", []int32{a, c}, hm(8, 0), hm(8, 10))
	b.in.Trips[len(b.in.Trips)-1].Mode = "tram"
	b.trip("trolley", "r1", []int32{a, c}, hm(8, 5), hm(8, 30))
	b.in.Trips[len(b.in.Trips)-1].Mode = "trolley"
	tt := b.build(t)
	q := Query{From: ll(0, 0), To: ll(5000, 0), After: at(hm(7, 50)), N: 5}
	for _, c := range []struct {
		modes []string
		want  []string
	}{
		{nil, []string{"tram", "trolley"}},
		{[]string{"bus"}, []string{"trolley"}}, // bus covers the trolley
		{[]string{"tram", "metro"}, []string{"tram"}},
		{[]string{"bus", "tram"}, []string{"tram", "trolley"}},
		{[]string{"suburban"}, nil},
	} {
		q.Modes = c.modes
		var got []string
		for _, it := range tt.Plan(q).Itineraries {
			for _, l := range it.Legs {
				if l.Kind == KindRide {
					got = append(got, l.Line)
				}
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("modes %v: rides %v, want %v", c.modes, got, c.want)
		}
	}
}
