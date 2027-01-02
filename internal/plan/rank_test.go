package plan

import (
	"encoding/json"
	"slices"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestRankAndGroup_RiderScoreDemotesShortFirstBusTransfer(t *testing.T) {
	// Thessaloniki-style: 3K (2 hops) -> 52 departs earlier and arrives 1 min earlier than direct 52.
	transfer := Itinerary{
		DepartAt: 1000, ArriveAt: 2740, DurationS: 1740, Transfers: 1,
		Legs: []Leg{
			{Kind: KindRide, Line: "oseth:3K", Mode: "bus", Hops: 2, From: Place{Stop: strPtr("s1"), Lat: 40.63, Lon: 22.94}, To: Place{Stop: strPtr("s2"), Lat: 40.635, Lon: 22.945}},
			{Kind: KindRide, Line: "oseth:52", Mode: "bus", Hops: 6, From: Place{Stop: strPtr("s2"), Lat: 40.635, Lon: 22.945}, To: Place{Stop: strPtr("s9"), Lat: 40.65, Lon: 22.96}},
		},
	}
	direct := Itinerary{
		DepartAt: 1120, ArriveAt: 2800, DurationS: 1680, Transfers: 0,
		Legs: []Leg{
			{Kind: KindRide, Line: "oseth:52", Mode: "bus", Hops: 8, From: Place{Stop: strPtr("s1"), Lat: 40.63, Lon: 22.94}, To: Place{Stop: strPtr("s9"), Lat: 40.65, Lon: 22.96}},
		},
	}

	got := RankAndGroup([]Itinerary{transfer, direct}, 5)
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if got[0].Transfers != 0 || got[0].Legs[0].Line != "oseth:52" {
		t.Fatalf("got[0] = %+v, want direct oseth:52 first", got[0])
	}
}

func TestRiderScore_SmallSavingUsesDirectDepartureWait(t *testing.T) {
	legs := []Leg{
		{Kind: KindRide, Line: "oasa:040", Mode: "bus", Hops: 5, From: Place{Stop: strPtr("a"), Lat: 37.98, Lon: 23.73}, To: Place{Stop: strPtr("m"), Lat: 37.97, Lon: 23.72}},
		{Kind: KindRide, Line: "oasa:52", Mode: "bus", Hops: 5, From: Place{Stop: strPtr("m"), Lat: 37.97, Lon: 23.72}, To: Place{Stop: strPtr("z"), Lat: 37.96, Lon: 23.71}},
	}
	directLegs := []Leg{
		{Kind: KindRide, Line: "oasa:52", Mode: "bus", Hops: 12, From: Place{Stop: strPtr("a"), Lat: 37.98, Lon: 23.73}, To: Place{Stop: strPtr("z"), Lat: 37.96, Lon: 23.71}},
	}
	xfer := func(dur int64) Itinerary {
		return Itinerary{DepartAt: 1000, ArriveAt: 1000 + dur, DurationS: dur, Transfers: 1, Legs: legs}
	}
	direct := func(dep, dur int64) Itinerary {
		return Itinerary{DepartAt: dep, ArriveAt: dep + dur, DurationS: dur, Transfers: 0, Legs: directLegs}
	}
	anchor := func(it Itinerary) int64 { return it.DurationS + it.DepartAt }

	// Exact 8 min saving (480 s) is penalized; 9 min (540 s) is not.
	if got, want := RiderScore(xfer(22*60), anchor(direct(1000, 30*60))), int64(22*60+2*smallSavingPenaltyS); got != want {
		t.Fatalf("exact 8 min score = %d, want %d", got, want)
	}
	if got, want := RiderScore(xfer(21*60), anchor(direct(1000, 30*60))), int64(21*60+transferPenaltyS); got != want {
		t.Fatalf("9 min score = %d, want %d", got, want)
	}
	// A direct leaving 50 min later does not trigger the small-saving penalty on a 35 min transfer.
	if got, want := RiderScore(xfer(35*60), anchor(direct(1000+50*60, 40*60))), int64(35*60+transferPenaltyS); got != want {
		t.Fatalf("later direct score = %d, want %d", got, want)
	}
	// A direct leaving 12 min later (30 min ride) arrives after a 29 min transfer: not small-saving.
	if got, want := RiderScore(xfer(29*60), anchor(direct(1000+12*60, 30*60))), int64(29*60+transferPenaltyS); got != want {
		t.Fatalf("12 min later direct score = %d, want %d", got, want)
	}
}

func TestRankAndGroup_SmallSavingUsesDirectAnchorNotShortestDuration(t *testing.T) {
	// Direct now rides 30 min; a shorter 20 min direct leaves 60 min later (arrives 80 min);
	// a 21 min transfer saves 9 min against the working direct now, so it must not be penalized
	// just because the later direct has a shorter duration.
	directNow := Itinerary{DepartAt: 1000, ArriveAt: 1000 + 30*60, DurationS: 30 * 60, Transfers: 0,
		Legs: []Leg{{Kind: KindRide, Line: "oasa:040", Mode: "bus", Hops: 12,
			From: Place{Stop: strPtr("a"), Lat: 37.98, Lon: 23.73}, To: Place{Stop: strPtr("z"), Lat: 37.96, Lon: 23.71}}}}
	directLater := Itinerary{DepartAt: 1000 + 60*60, ArriveAt: 1000 + 80*60, DurationS: 20 * 60, Transfers: 0,
		Legs: []Leg{{Kind: KindRide, Line: "oasa:A2", Mode: "bus", Hops: 12,
			From: Place{Stop: strPtr("a"), Lat: 37.98, Lon: 23.73}, To: Place{Stop: strPtr("z"), Lat: 37.96, Lon: 23.71}}}}
	transfer := Itinerary{DepartAt: 1000, ArriveAt: 1000 + 21*60, DurationS: 21 * 60, Transfers: 1,
		Legs: []Leg{
			{Kind: KindRide, Line: "oasa:040", Mode: "bus", Hops: 5,
				From: Place{Stop: strPtr("a"), Lat: 37.98, Lon: 23.73}, To: Place{Stop: strPtr("m"), Lat: 37.97, Lon: 23.72}},
			{Kind: KindRide, Line: "oasa:52", Mode: "bus", Hops: 5,
				From: Place{Stop: strPtr("m"), Lat: 37.97, Lon: 23.72}, To: Place{Stop: strPtr("z"), Lat: 37.96, Lon: 23.71}},
		}}
	got := RankAndGroup([]Itinerary{directLater, directNow, transfer}, 3)
	if len(got) != 3 || got[0].Transfers != 1 {
		t.Fatalf("first option transfers = %d, want transfer first", got[0].Transfers)
	}
}

func TestRankAndGroup_LaterDeparturePaysWait(t *testing.T) {
	// Same direct ride: the later bus is faster but arrives 100 s later. The wait for
	// leaving later counts, so the option that arrives first stays first.
	from := Place{Stop: strPtr("oasa:a"), Lat: 37.98, Lon: 23.73}
	to := Place{Stop: strPtr("oasa:b"), Lat: 37.96, Lon: 23.72}
	mk := func(line string, dep, dur int64) Itinerary {
		return Itinerary{DepartAt: dep, ArriveAt: dep + dur, DurationS: dur, Transfers: 0,
			Legs: []Leg{{Kind: KindRide, Line: line, Mode: "bus", Hops: 5, From: from, To: to}}}
	}
	earlier := mk("oasa:040", 1000, 1200) // arrives 2200
	later := mk("oasa:A2", 1800, 500)     // arrives 2300 after a 13 min wait
	got := RankAndGroup([]Itinerary{later, earlier}, 2)
	if len(got) != 2 || got[0].Legs[0].Line != "oasa:040" {
		t.Fatalf("first option = %q, want oasa:040 (arrives earlier)", got[0].Legs[0].Line)
	}
}

func TestRankAndGroup_PrefersShorterWalkWhenTimeIsClose(t *testing.T) {
	from := Place{Stop: strPtr("oasa:a"), Lat: 37.98, Lon: 23.73}
	to := Place{Stop: strPtr("oasa:b"), Lat: 37.96, Lon: 23.72}
	mk := func(line string, duration int64, walk int, destination string) Itinerary {
		return Itinerary{
			DepartAt: 1000, ArriveAt: 1000 + duration, DurationS: duration, WalkM: walk,
			Legs: []Leg{{Kind: KindRide, Line: line, Mode: "bus", Hops: 5, From: from, To: Place{Stop: strPtr(destination), Lat: to.Lat, Lon: to.Lon}}},
		}
	}
	got := RankAndGroup([]Itinerary{
		mk("oasa:long-walk", 30*60, 1400, "oasa:b"),
		mk("oasa:short-walk", 32*60, 650, "oasa:c"),
	}, 2)
	if len(got) != 2 || got[0].Legs[0].Line != "oasa:short-walk" {
		t.Fatalf("first option = %q, want shorter walk", got[0].Legs[0].Line)
	}
}

func TestRankAndGroup_CorridorGroupingFreesSlotsForMetro(t *testing.T) {
	from := Place{Stop: strPtr("oasa:syn"), Lat: 37.975, Lon: 23.735}
	to := Place{Stop: strPtr("oasa:fix"), Lat: 37.964, Lon: 23.726}
	mkBus := func(line string, dep, dur int64) Itinerary {
		return Itinerary{
			DepartAt: dep, ArriveAt: dep + dur, DurationS: dur, Transfers: 0,
			Legs: []Leg{{Kind: KindRide, Line: line, Mode: "bus", Hops: 5, From: from, To: to}},
		}
	}
	metro := Itinerary{
		DepartAt: 1200, ArriveAt: 2280, DurationS: 1080, Transfers: 0,
		Legs: []Leg{{Kind: KindRide, Line: "stasy:M2", Mode: "metro", Hops: 2,
			From: Place{Stop: strPtr("stasy:syn"), Lat: 37.975, Lon: 23.735},
			To:   Place{Stop: strPtr("stasy:fix"), Lat: 37.964, Lon: 23.726}}},
	}

	got := RankAndGroup([]Itinerary{
		mkBus("oasa:040", 1000, 900),
		mkBus("oasa:A2", 1060, 960),
		mkBus("oasa:B2", 1120, 1020),
		metro,
	}, 2)

	if len(got) != 2 {
		t.Fatalf("len=%d, want 2 (1 grouped bus corridor + 1 metro)", len(got))
	}
	if got[0].Legs[0].Line != "oasa:040" {
		t.Fatalf("primary line = %q, want oasa:040", got[0].Legs[0].Line)
	}
	wantAlts := []string{"oasa:A2", "oasa:B2"}
	if !slices.Equal(got[0].Legs[0].AltLines, wantAlts) {
		t.Fatalf("alt_lines = %v, want %v", got[0].Legs[0].AltLines, wantAlts)
	}
	if got[1].Legs[0].Line != "stasy:M2" {
		t.Fatalf("second option = %q, want stasy:M2", got[1].Legs[0].Line)
	}
}

func TestLegMarshalJSON_AltLinesOmitEmpty(t *testing.T) {
	noAlt, err := json.Marshal(Leg{Kind: KindRide, Line: "oasa:040", Mode: "bus"})
	if err != nil {
		t.Fatal(err)
	}
	if string(noAlt) != "" && json.Valid(noAlt) {
		var m map[string]any
		_ = json.Unmarshal(noAlt, &m)
		if _, ok := m["alt_lines"]; ok {
			t.Fatalf("expected alt_lines omitted when empty: %s", noAlt)
		}
	}

	withAlt, err := json.Marshal(Leg{Kind: KindRide, Line: "oasa:040", Mode: "bus", AltLines: []string{"oasa:A2", "oasa:B2"}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(withAlt, &m); err != nil {
		t.Fatal(err)
	}
	alts, ok := m["alt_lines"].([]any)
	if !ok || len(alts) != 2 {
		t.Fatalf("expected 2 alt_lines in JSON, got %s", withAlt)
	}
}
