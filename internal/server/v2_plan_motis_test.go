package server

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/motis"
)

// /v2/plan with MOTIS (contract §9, rev 26): a fake MOTIS serves the fixtures of internal/motis.

type motisPlan struct {
	v2Plan
	Planner string `json:"planner"`
}

// fakeMotis answers every /api/v6/plan with the fixture (mode "ok"), a 500 ("500"), an answer
// that comes too late ("slow") or the empty fixture ("empty"), and counts the calls: hits the plan
// questions, alt the second queries without the metro that Athens adds (staseis-rt#217).
type fakeMotis struct {
	*httptest.Server
	hits, alt atomic.Int32
}

func newFakeMotis(t *testing.T, mode string) *fakeMotis {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile("../motis/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ok, empty := read("plan-athens-metro.json"), read("plan-her-empty.json")
	f := &fakeMotis{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("transitModes") != "" {
			f.alt.Add(1)
		} else {
			f.hits.Add(1)
		}
		if r.URL.Path != "/api/v6/plan" {
			http.NotFound(w, r)
			return
		}
		switch mode {
		case "500":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "slow":
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		case "empty":
			w.Write(empty)
		default:
			w.Write(ok)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// syncLog is a log sink the shadow goroutine may write to while a test reads it.
type syncLog struct {
	mu sync.Mutex
	sb strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sb.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sb.String()
}

// withMotis wires App to the fake with the engine, and returns the log it writes.
func withMotis(f *fakeMotis, engine string, timeout time.Duration) (func(*App), *syncLog) {
	lg := &syncLog{}
	return func(a *App) {
		a.cfg.PlanEngine, a.cfg.MotisTimeout = engine, timeout
		a.motis = &motis.Client{Base: f.URL}
		a.log = slog.New(slog.NewTextHandler(lg, nil))
	}, lg
}

// 2026-12-04 07:30 Athens: the fixture's options leave at 08:00 to 08:14 (06:00Z to 06:14Z).
var friday0730 = time.Date(2026, 12, 4, 7, 30, 0, 0, gtfs.Athens)

const motisFrom, motisTo = "37.9755,23.7348", "38.0739,23.8113"

func TestV2PlanEngineRaptorNeverCallsMotis(t *testing.T) {
	f := newFakeMotis(t, "ok")
	edit, _ := withMotis(f, "raptor", time.Second)
	now := monday1020
	a := planAt(t, &now, edit)
	var p motisPlan
	if code, _ := v2get(t, a, "/v2/plan?from="+atS0+"&to="+atS3, &p); code != 200 || p.Planner != "raptor" || len(p.Itineraries) != 3 {
		t.Fatalf("%d %s", code, asJSON(p))
	}
	if n := f.hits.Load() + f.alt.Load(); n != 0 {
		t.Fatalf("MOTIS called %d times", n)
	}
}

func TestV2PlanEngineMotisUsesItsAnswer(t *testing.T) {
	f := newFakeMotis(t, "ok")
	edit, _ := withMotis(f, "motis", time.Second)
	now := friday0730
	a := planAt(t, &now, edit)
	var p motisPlan
	code, _ := v2get(t, a, "/v2/plan?from="+motisFrom+"&to="+motisTo+"&n=2", &p)
	if code != 200 || p.Planner != "motis" {
		t.Fatalf("%d planner %q", code, p.Planner)
	}
	if len(p.Itineraries) != 2 || p.Itineraries[0].DepartAt != time.Date(2026, 12, 4, 8, 0, 0, 0, gtfs.Athens).Unix() {
		t.Fatalf("itineraries %s", asJSON(p.Itineraries))
	}
	for _, it := range p.Itineraries {
		if len(it.Legs) < 3 || it.Legs[0].Kind != "walk" || it.Legs[len(it.Legs)-1].Kind != "walk" {
			t.Fatalf("itinerary %s", asJSON(it))
		}
	}
	// Ids the adapters do not know (the test feed has no metro) are left out of the maps, no error.
	if len(p.Lines) != 0 || len(p.Stops) != 0 {
		t.Errorf("lines %s stops %s", asJSON(p.Lines), asJSON(p.Stops))
	}
	if f.hits.Load() != 1 || f.alt.Load() != 1 {
		t.Errorf("MOTIS called %d times, %d without the metro", f.hits.Load(), f.alt.Load())
	}
}

func TestV2PlanEngineMotisFallsBackToRaptor(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		timeout time.Duration
	}{{"500", time.Second}, {"slow", 50 * time.Millisecond}, {"empty", time.Second}} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFakeMotis(t, tc.mode)
			edit, lg := withMotis(f, "motis", tc.timeout)
			now := monday1020
			a := planAt(t, &now, edit)
			var p motisPlan
			if code, _ := v2get(t, a, "/v2/plan?from="+atS0+"&to="+atS3, &p); code != 200 || p.Planner != "raptor" || len(p.Itineraries) != 3 {
				t.Fatalf("%d %s", code, asJSON(p))
			}
			if f.hits.Load() != 1 || !strings.Contains(lg.String(), "plan: motis fallback") {
				t.Errorf("hits %d log %q", f.hits.Load(), lg.String())
			}
			if _, ok := p.Lines["oasa:L"]; !ok {
				t.Errorf("RAPTOR lines %s", asJSON(p.Lines))
			}
		})
	}
}

func TestV2PlanEngineShadowAnswersRaptorAndAsksMotisOnce(t *testing.T) {
	f := newFakeMotis(t, "ok")
	edit, lg := withMotis(f, "shadow", time.Second)
	now := monday1020
	a := planAt(t, &now, edit)
	var p motisPlan
	if code, _ := v2get(t, a, "/v2/plan?from="+atS0+"&to="+atS3, &p); code != 200 || p.Planner != "raptor" || len(p.Itineraries) != 3 {
		t.Fatalf("%d %s", code, asJSON(p))
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(lg.String(), "plan: shadow") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	logged := lg.String()
	if f.hits.Load() != 1 || !strings.Contains(logged, "plan: shadow") || !strings.Contains(logged, "raptor_n=3") || !strings.Contains(logged, "motis_n=") {
		t.Fatalf("hits %d log %q", f.hits.Load(), logged)
	}
}

func TestV2PlanShadowSkippedWhenBusy(t *testing.T) {
	f := newFakeMotis(t, "ok")
	edit, _ := withMotis(f, "shadow", time.Second)
	now := monday1020
	a := planAt(t, &now, edit)
	for range shadowSlots {
		a.shadowSem <- struct{}{}
	}
	var p motisPlan
	if code, _ := v2get(t, a, "/v2/plan?from="+atS0+"&to="+atS3, &p); code != 200 || p.Planner != "raptor" {
		t.Fatalf("%d %s", code, asJSON(p))
	}
	time.Sleep(100 * time.Millisecond)
	if n := f.hits.Load() + f.alt.Load(); n != 0 {
		t.Fatalf("MOTIS called %d times with every shadow slot taken", n)
	}
}
