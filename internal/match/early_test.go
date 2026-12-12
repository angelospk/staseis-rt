package match

import (
	"testing"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfs/gtfstest"
)

// One trip an hour (T00 10:00, T01 11:00), stops 10 min apart: an early bus on T00 has no other
// trip to fall back to.
func hourlyMatcher(t *testing.T) *Matcher {
	f := gtfstest.StraightLine{Stops: 5, Trips: 2, First: 10 * 3600, Headway: 60, Leg: 10}.Feed(t)
	return New(f, NewRouteMapper(f, noStops), Memory)
}

// commitEarly runs v on T00 between 5 and 9 minutes early for three fixes, so it commits.
func commitEarly(t *testing.T, m *Matcher, vid string) {
	t.Helper()
	for _, s := range []struct {
		p         float64
		h, n, sec int
		wantDelay int
	}{{1.0, 10, 5, 0, -300}, {1.5, 10, 8, 0, -420}, {2.0, 10, 11, 0, -540}} {
		r := m.MatchLine("L", []Obs{obs(vid, s.p, at(s.h, s.n, s.sec))})[0]
		if tripID(m, r) != "T00" || r.Delay != s.wantDelay {
			t.Fatalf("setup at %02d:%02d: %q delay %d", s.h, s.n, tripID(m, r), r.Delay)
		}
	}
	if cm := m.commits[vid]; cm == nil || !cm.committed {
		t.Fatalf("setup: %s not committed", vid)
	}
}

// rt#116: a bus that already holds its trip keeps it when it runs up to CandidateBefore early,
// and the delay it reports is the real one.
func TestCommittedTripToleratesEarlyFix(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	r := m.MatchLine("L", []Obs{obs("v", 3.0, at(10, 15, 0))})[0] // stop 3 is due 10:30
	if tripID(m, r) != "T00" || r.Delay != -CandidateBefore || r.Why != "" {
		t.Fatalf("at -900 s: trip %q delay %d why %q, want T00 -900", tripID(m, r), r.Delay, r.Why)
	}
}

func TestCommittedTripRejectsBeyondCandidateBefore(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	r := m.MatchLine("L", []Obs{obs("v", 3.0, at(10, 14, 59))})[0]
	if r.Matched() || r.Why != WhyTooEarly {
		t.Fatalf("at -901 s: trip %q why %q, want unmatched too_early", tripID(m, r), r.Why)
	}
}

// Acquiring a trip keeps the MinDelay floor: a new vehicle, and one that has not committed yet.
func TestAcquiringTripKeepsMinDelay(t *testing.T) {
	m := hourlyMatcher(t)
	if r := m.MatchLine("L", []Obs{obs("w", 3.0, at(10, 19, 59))})[0]; r.Matched() || r.Why != WhyTooEarly {
		t.Fatalf("fresh vehicle at -601 s: trip %q why %q", tripID(m, r), r.Why)
	}
	if r := m.MatchLine("L", []Obs{obs("x", 3.0, at(10, 20, 0))})[0]; tripID(m, r) != "T00" || r.Delay != MinDelay {
		t.Fatalf("fresh vehicle at -600 s: trip %q delay %d", tripID(m, r), r.Delay)
	}

	m = hourlyMatcher(t)
	m.MatchLine("L", []Obs{obs("v", 1.0, at(10, 5, 0))})
	m.MatchLine("L", []Obs{obs("v", 1.5, at(10, 8, 0))}) // two fixes: not committed
	if r := m.MatchLine("L", []Obs{obs("v", 3.0, at(10, 18, 20))})[0]; r.Matched() || r.Why != WhyTooEarly {
		t.Fatalf("uncommitted vehicle at -700 s: trip %q why %q", tripID(m, r), r.Why)
	}
}

// A commitment older than RunGapS starts a new run, which acquires its trip like any other.
func TestStaleCommitKeepsMinDelay(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	r := m.MatchLine("L", []Obs{obs("v", 3.5, at(10, 23, 20))})[0] // stop 3.5 due 10:35; 12 min gap
	if r.Matched() || r.Why != WhyTooEarly {
		t.Fatalf("after a gap at -700 s: trip %q why %q", tripID(m, r), r.Why)
	}
}

// The early allowance belongs to the vehicle holding the trip, never to another vehicle, and
// the reason another vehicle gets agrees with that.
func TestEarlyAllowanceIsTheOwners(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	if r := m.MatchLine("L", []Obs{obs("w", 3.0, at(10, 18, 20))})[0]; r.Matched() || r.Why != WhyTooEarly {
		t.Fatalf("w alone at -700 s on v's trip: trip %q why %q", tripID(m, r), r.Why)
	}
	res := m.MatchLine("L", []Obs{obs("v", 2.9, at(10, 18, 30)), obs("w", 3.0, at(10, 18, 30))})
	if tripID(m, res[0]) != "T00" || res[0].Delay != -630 {
		t.Fatalf("v: trip %q delay %d, want T00 -630", tripID(m, res[0]), res[0].Delay)
	}
	if res[1].Matched() || res[1].Why != WhyTooEarly {
		t.Fatalf("w: trip %q why %q, want unmatched too_early", tripID(m, res[1]), res[1].Why)
	}
}

// A committed vehicle that jumps back more than a stop is not kept on its trip.
func TestCommittedBackwardsFixRejected(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	r := m.MatchLine("L", []Obs{obs("v", 0.8, at(10, 12, 0))})[0]
	if r.Matched() || r.Why != WhyBackwards {
		t.Fatalf("backwards: trip %q why %q, want unmatched backwards", tripID(m, r), r.Why)
	}
}

// The unmatched reason runs the same eligibility check as scoring: for a fix the committed
// vehicle may run early, why finds a fitting trip instead of naming it too early.
func TestWhyAgreesWithEarlyAllowance(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	o := obs("v", 3.0, at(10, 16, 40)) // -800 s
	r := &Result{VehicleID: "v", Line: "L", RouteCode: o.RouteCode, Lat: o.Lat, Lon: o.Lon,
		Bearing: o.Heading, Time: o.Time, Trip: -1}
	if len(m.baseCandidates("L", r)) == 0 {
		t.Fatal("scoring found no trip at -800 s")
	}
	if why := m.why("L", r); why != WhyTaken {
		t.Fatalf("why %q, want taken (scoring accepts the fix)", why)
	}
	w := *r
	w.VehicleID = "w"
	if len(m.baseCandidates("L", &w)) != 0 || m.why("L", &w) != WhyTooEarly {
		t.Fatalf("another vehicle at -800 s: why %q", m.why("L", &w))
	}
}

// The allowance covers the held trip on its own service day only, and only for its holder.
func TestEarlyAllowanceNeedsSameTripAndDay(t *testing.T) {
	m := hourlyMatcher(t)
	commitEarly(t, m, "v")
	r := &Result{VehicleID: "v", RouteCode: "SH", Time: at(10, 16, 40)}
	t00, t01 := int32(0), int32(1)
	if m.Feed.Trips[t00].ID != "T00" || m.Feed.Trips[t01].ID != "T01" {
		t.Fatal("trip order")
	}
	for _, c := range []struct {
		name string
		vid  string
		ct   gtfs.Candidate
		want float64
	}{
		{"held trip", "v", gtfs.Candidate{Trip: t00, Day: monday}, -CandidateBefore},
		{"next service day", "v", gtfs.Candidate{Trip: t00, Day: monday.AddDate(0, 0, 1)}, MinDelay},
		{"previous service day", "v", gtfs.Candidate{Trip: t00, Day: monday.AddDate(0, 0, -1)}, MinDelay},
		{"another trip", "v", gtfs.Candidate{Trip: t01, Day: monday}, MinDelay},
		{"another vehicle", "w", gtfs.Candidate{Trip: t00, Day: monday}, MinDelay},
	} {
		rr := *r
		rr.VehicleID = c.vid
		if got := m.minDelay(&rr, c.ct); got != c.want {
			t.Errorf("%s: floor %v, want %v", c.name, got, c.want)
		}
	}
	other := *r
	other.RouteCode = "OTHER"
	if got := m.minDelay(&other, gtfs.Candidate{Trip: t00, Day: monday}); got != MinDelay {
		t.Errorf("another route code: floor %v", got)
	}
	late := *r
	late.Time = at(10, 21, 1) // last fix 10:11:00
	if got := m.minDelay(&late, gtfs.Candidate{Trip: t00, Day: monday}); got != MinDelay {
		t.Errorf("stale commit: floor %v", got)
	}
}
