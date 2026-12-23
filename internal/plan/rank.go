package plan

import (
	"slices"
	"sort"

	"github.com/angelospk/athens-transit-rt/internal/geo"
)

const (
	transferPenaltyS      = 8 * 60
	shortFirstBusPenaltyS = 10 * 60
	smallSavingPenaltyS   = 8 * 60
	corridorStopMaxM      = 100.0
	corridorDurationMaxS  = 5 * 60
	corridorDepartMaxS    = 15 * 60
)

func isRailMode(mode string) bool {
	return mode == "metro" || mode == "tram" || mode == "suburban"
}

func firstRideLeg(it Itinerary) *Leg {
	for i := range it.Legs {
		if it.Legs[i].Kind == KindRide {
			return &it.Legs[i]
		}
	}
	return nil
}

func rideLegs(it Itinerary) []int {
	var idx []int
	for i := range it.Legs {
		if it.Legs[i].Kind == KindRide {
			idx = append(idx, i)
		}
	}
	return idx
}

// RiderScore computes a practical commuter cost in seconds: total duration plus penalties for
// transfers, short non-rail first legs (<= 2 hops when a direct option exists), and transfers that
// save less than 8 minutes over the fastest direct option.
func RiderScore(it Itinerary, bestDirectDurationS int64) int64 {
	score := it.DurationS + int64(it.Transfers)*transferPenaltyS
	if bestDirectDurationS > 0 && it.Transfers > 0 {
		if first := firstRideLeg(it); first != nil && first.Hops > 0 && first.Hops <= 2 && !isRailMode(first.Mode) {
			score += shortFirstBusPenaltyS
		}
		if it.DurationS >= bestDirectDurationS-transferPenaltyS {
			score += smallSavingPenaltyS
		}
	}
	return score
}

func bestDirectDuration(its []Itinerary) int64 {
	var best int64
	for _, it := range its {
		if it.Transfers == 0 && (best == 0 || it.DurationS < best) {
			best = it.DurationS
		}
	}
	return best
}

func sameStopOrNear(a, b Place) bool {
	if a.Stop != nil && b.Stop != nil && *a.Stop == *b.Stop {
		return true
	}
	return geo.Dist(geo.XY(a.Lat, a.Lon), geo.XY(b.Lat, b.Lon)) <= corridorStopMaxM
}

func sameCorridor(a, b Itinerary) bool {
	if a.Transfers != b.Transfers {
		return false
	}
	depDiff := a.DepartAt - b.DepartAt
	if depDiff < 0 {
		depDiff = -depDiff
	}
	if depDiff > corridorDepartMaxS {
		return false
	}
	diff := a.DurationS - b.DurationS
	if diff < 0 {
		diff = -diff
	}
	if diff > corridorDurationMaxS {
		return false
	}
	ra, rb := rideLegs(a), rideLegs(b)
	if len(ra) == 0 || len(ra) != len(rb) {
		return false
	}
	anyDiffLine := false
	for k := range ra {
		la, lb := a.Legs[ra[k]], b.Legs[rb[k]]
		if la.Mode != lb.Mode {
			return false
		}
		if !sameStopOrNear(la.From, lb.From) || !sameStopOrNear(la.To, lb.To) {
			return false
		}
		if la.Line != lb.Line {
			anyDiffLine = true
		}
	}
	return anyDiffLine
}

func cloneItinerary(it Itinerary) Itinerary {
	out := it
	out.Legs = make([]Leg, len(it.Legs))
	for i, l := range it.Legs {
		out.Legs[i] = l
		if len(l.AltLines) > 0 {
			out.Legs[i].AltLines = slices.Clone(l.AltLines)
		}
	}
	return out
}

func mergeAltLines(dst *Itinerary, src Itinerary) {
	rd, rs := rideLegs(*dst), rideLegs(src)
	for k := range rd {
		dl := &dst.Legs[rd[k]]
		sl := src.Legs[rs[k]]
		addAlt := func(line string) {
			if line == "" || line == dl.Line || slices.Contains(dl.AltLines, line) {
				return
			}
			dl.AltLines = append(dl.AltLines, line)
		}
		addAlt(sl.Line)
		for _, alt := range sl.AltLines {
			addAlt(alt)
		}
	}
}

// RankAndGroup ranks itineraries by RiderScore, merges co-serving corridor alternatives into
// single options with AltLines populated on differing ride legs, and returns at most n options
// (when n >= 0). Never returns nil.
func RankAndGroup(its []Itinerary, n int) []Itinerary {
	if len(its) == 0 {
		return []Itinerary{}
	}
	bestDirect := bestDirectDuration(its)
	type scored struct {
		it    Itinerary
		score int64
	}
	list := make([]scored, len(its))
	for i, it := range its {
		list[i] = scored{it: it, score: RiderScore(it, bestDirect)}
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.score != b.score {
			return a.score < b.score
		}
		if a.it.ArriveAt != b.it.ArriveAt {
			return a.it.ArriveAt < b.it.ArriveAt
		}
		if a.it.Transfers != b.it.Transfers {
			return a.it.Transfers < b.it.Transfers
		}
		return a.it.DepartAt < b.it.DepartAt
	})

	out := make([]Itinerary, 0, len(list))
	for _, s := range list {
		merged := false
		for i := range out {
			if sameCorridor(out[i], s.it) {
				mergeAltLines(&out[i], s.it)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, cloneItinerary(s.it))
		}
	}
	if n >= 0 && len(out) > n {
		out = out[:n]
	}
	return out
}
