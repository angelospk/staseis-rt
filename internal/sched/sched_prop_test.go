package sched

import (
	"math/rand/v2"
	"testing"
)

// Random demand must use every available request slot until either the budget or
// all demand is exhausted. This protects the work-conserving scheduler rule.
func TestPropWorkConserving(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	for i := 0; i < 20_000; i++ {
		var demand [numTiers]float64
		for _, tier := range []Tier{Watched, Dense, Other} {
			if r.IntN(3) > 0 {
				demand[tier] = r.Float64() * 8
			}
		}
		budget := 1 + r.Float64()*6
		stretch := allocate(budget, demand)
		used, want := 0.0, 0.0
		for tier, d := range demand {
			want += d
			if d > 0 {
				used += d / stretch[tier]
			}
		}
		if used+1e-6 < min(budget, want) {
			t.Fatalf("budget %.2f demand %v used %.2f", budget, demand, used)
		}
	}
}
