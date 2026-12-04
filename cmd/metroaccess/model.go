package main

import (
	"fmt"
	"math"
	"slices"
)

// The model (docs/research/2026-12-04-metro-access.md). All numbers are round on purpose: the
// inputs (an OSM entrance point, a depth) are not better than that.
const (
	walkSpeed    = 1.2  // m/s on the flat
	detour       = 1.3  // straight line × 1.3 for corridors and streets
	boxRadiusM   = 25.0 // the station box: an entrance inside it walks nothing
	vertSpeed    = 0.5  // m/s up or down: escalators at about 0.75 m/s along 30°, and many people walk on them
	minVerticalM = 4.0  // a station at grade still has a footbridge or underpass
	gateInS      = 15   // ticket gate going in
	gateOutS     = 10   // exit gate going out
	platformS    = 30   // from the stairs to the boarding spot, or the other way
	roundS       = 5    // times are round to 5 s
	maxS         = 600  // above this the input is wrong
)

func walkS(distM float64) float64 {
	return math.Max(0, distM-boxRadiusM) * detour / walkSpeed
}

func vertS(depthM float64) float64 { return math.Max(depthM, minVerticalM) / vertSpeed }

func round5(x float64) int { return int(math.Round(x/roundS)) * roundS }

// enterS is the time from an entrance distM metres from the station point to the platform
// depthM metres down.
func enterS(distM, depthM float64) int { return round5(rawEnterS(distM, depthM)) }

// rawEnterS and rawExitS are the times before rounding. A median over entrances rounds them once.
func rawEnterS(distM, depthM float64) float64 {
	return walkS(distM) + gateInS + vertS(depthM) + platformS
}

// exitS is the time from the platform to the same entrance.
func exitS(distM, depthM float64) int { return round5(rawExitS(distM, depthM)) }

func rawExitS(distM, depthM float64) float64 {
	return walkS(distM) + gateOutS + vertS(depthM) + platformS
}

// transferVerticalM is the climb of a change by the concourse: up from one platform to the
// concourse level, down to the other.
func transferVerticalM(concourseM, depthA, depthB float64) float64 {
	return math.Abs(depthA-concourseM) + math.Abs(depthB-concourseM)
}

// transferS is the time of a change between two platforms of one station: the walk from the
// first platform to its stairs, the corridor and the climb, and the walk on the second platform.
func transferS(corridorM, concourseM, depthA, depthB float64) int {
	return round5(2*platformS + corridorM/walkSpeed + transferVerticalM(concourseM, depthA, depthB)/vertSpeed)
}

// medianS is the median of times, round to 5 s; 0 for none.
func medianS(v []int) int {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return round5(float64(s[len(s)/2-1]+s[len(s)/2]) / 2)
}

func medianF(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// distM is the distance in metres between two points in degrees (flat earth, fine for 200 m).
func distM(lat1, lon1, lat2, lon2 float64) float64 {
	dy := (lat2 - lat1) * 111320
	dx := (lon2 - lon1) * 111320 * math.Cos((lat1+lat2)/2*math.Pi/180)
	return math.Hypot(dx, dy)
}

func checkS(what string, v int) error {
	if v <= 0 || v > maxS {
		return fmt.Errorf("%s = %d s, outside 1..%d", what, v, maxS)
	}
	return nil
}
