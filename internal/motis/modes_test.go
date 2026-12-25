package motis

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

// The rider's modes go to MOTIS as transitModes; a metro trip it returns anyway is dropped, and
// without the metro the second (metro-less) query is not asked.
func TestItinerariesModes(t *testing.T) {
	answer, err := os.ReadFile("testdata/plan-athens-metro.json")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("transitModes"))
		mu.Unlock()
		w.Write(answer)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL}
	from, to := plan.LatLon{Lat: 37.9755, Lon: 23.7348}, plan.LatLon{Lat: 38.0739, Lon: 23.8113}
	after, end := unix("2026-12-04T05:50:00Z"), time.Unix(unix("2026-12-05T01:00:00Z"), 0)
	access := func(string) (int, int, bool) { return 300, 300, true }
	its, err := c.Itineraries(context.Background(), from, to, after, false, 3, end, Options{Access: access, Modes: []string{"bus", "tram", "suburban"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "BUS,COACH,TRAM,SUBURBAN,REGIONAL_RAIL,HIGHSPEED_RAIL,LONG_DISTANCE,NIGHT_RAIL" {
		t.Fatalf("asked %q", asked)
	}
	for _, it := range its {
		for _, l := range it.Legs {
			if l.Kind == plan.KindRide && l.Mode == "metro" {
				t.Fatalf("a metro ride came through: %+v", it)
			}
		}
	}
	// Only the metro: one query too.
	asked = nil
	if _, err := c.Itineraries(context.Background(), from, to, after, false, 3, end, Options{Access: access, Modes: []string{"metro"}}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "SUBWAY" {
		t.Fatalf("metro only asked %q", asked)
	}
}
