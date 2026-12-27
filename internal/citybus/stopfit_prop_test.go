package citybus

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

// Stop fitting must preserve route order on an out-and-back shape and keep each
// stop close to its fitted point. Exact coordinates are intentionally avoided
// because a turnaround can have more than one equally good projection.
func TestPropStopFit(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	for i := 0; i < 2_000; i++ {
		n := 4 + r.IntN(6)
		length := 0.01 * float64(n)
		raw := &RawCity{Lines: []RawLine{{Code: "L", Name: "X", Color: "#000000", TextColor: "#ffffff", Routes: []RawRouteRef{{Code: "91", Name: "X", Direction: 1}}}}}
		var sequence []RawSeq
		metresPerLon := math.Cos(35.3*math.Pi/180) * 111195
		for k := 0; k < 2*n; k++ {
			x := (float64(k) + 0.5) * length / float64(n)
			lon := x
			if x > length {
				lon = 2*length - x
			}
			code := fmt.Sprint("S", k)
			lat := 35.3 + (r.Float64()-0.5)*0.0003
			raw.Stops = append(raw.Stops, RawStop{
				Code: code, Name: code, Latitude: Num(lat), Longitude: Num(25.1 + lon),
				LineCodes: []string{"L"}, RouteCodes: []string{"91"},
			})
			sequence = append(sequence, RawSeq{Sequence: k + 1, Code: code})
		}
		raw.Sequences = map[string][]RawSeq{"91": sequence}
		raw.Points = map[string][]RawPoints{"L": {{
			RouteCode: "91",
			RoutePoints: []RawPoint{
				{Sequence: 0, Latitude: 35.3, Longitude: 25.1},
				{Sequence: 1, Latitude: 35.3, Longitude: Num(25.1 + length)},
				{Sequence: 2, Latitude: 35.3001, Longitude: Num(25.1 + length)},
				{Sequence: 3, Latitude: 35.3001, Longitude: 25.1},
			},
		}}}

		model := buildModel(raw).Routes["91"]
		for k := range raw.Stops {
			point := pointAt(model.Shape, model.Cum, model.StopM[k])
			stop := raw.Stops[k]
			dy := (point[0] - float64(stop.Latitude)) * 111195
			dx := (point[1] - float64(stop.Longitude)) * metresPerLon
			if distance := math.Hypot(dx, dy); distance > 40 {
				t.Fatalf("stop %d is %.0f m off", k, distance)
			}
			if k > 0 && model.StopM[k] < model.StopM[k-1] {
				t.Fatalf("stop metre decreases at %d: %v", k, model.StopM)
			}
		}
	}
}
