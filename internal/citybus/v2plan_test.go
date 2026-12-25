package citybus

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/motis"
)

// GET /{city}/v2/plan (contract §9, rev 26) with a fake MOTIS that serves testdata/plan-her*.json.

func motisServer(t *testing.T, file string, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if status != 200 {
			http.Error(w, "boom", status)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// herCity is Heraklion with the stops and lines of the fixture, 2026-12-04 17:00 Athens, and
// MOTIS at base ("" = off).
func herCity(t *testing.T, base string) *Service {
	t.Helper()
	c := testCity(t, &fake{}, t.TempDir())
	c.Conf.ID = "her"
	st := func(code string, lat, lon float64, lines ...string) *Stop {
		return &Stop{Code: code, Name: "S" + code, Lat: lat, Lon: lon, Lines: lines}
	}
	ln := func(code string) *Line {
		return &Line{Code: code, Name: "L" + code, Color: "112233", TextColor: "ffffff"}
	}
	l11, l20, l21 := ln("11"), ln("20"), ln("21")
	c.model = &Model{
		Lines:      []*Line{l11, l20, l21},
		LineByCode: map[string]*Line{"11": l11, "20": l20, "21": l21},
		Stops: map[string]*Stop{
			"0114": st("0114", 35.3392, 25.1336, "11"), "2018": st("2018", 35.32, 25.10, "11", "20"),
			"2012": st("2012", 35.308, 25.078, "20", "21"), "0118": st("0118", 35.33, 25.12, "11", "21"),
		},
		Routes: map[string]*Route{},
	}
	c.boarded = true
	c.now = func() time.Time { return time.Date(2026, 12, 4, 17, 0, 0, 0, athensLoc) }
	if base != "" {
		c.motis = &motis.Client{Base: base}
		c.motisTimeout = time.Second
	}
	return serviceWith(t, c)
}

const herFrom, herTo = "35.3392,25.1336", "35.308,25.078"

func TestV2PlanOffWithoutMotisURL(t *testing.T) {
	s := herCity(t, "")
	if code, body := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo); code != 404 || body["error"] != "not_found" {
		t.Fatalf("%d %v", code, body)
	}
}

func TestV2PlanHeraklion(t *testing.T) {
	srv, hits := motisServer(t, "plan-her.json", 200)
	s := herCity(t, srv.URL)
	code, body := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo)
	if code != 200 || body["planner"] != "motis" || body["service_day"] != "2026-12-04" || body["last"] != false {
		t.Fatalf("%d %v", code, body)
	}
	its := body["itineraries"].([]any)
	if len(its) != 3 || hits.Load() != 1 {
		t.Fatalf("%d itineraries, %d MOTIS calls", len(its), hits.Load())
	}
	var rideLines []string
	for _, l := range its[0].(map[string]any)["legs"].([]any) {
		if l := l.(map[string]any); l["kind"] == "ride" {
			rideLines = append(rideLines, l["line"].(string))
			if !strings.HasPrefix(l["run"].(string), "her:run:") {
				t.Errorf("run %v", l["run"])
			}
		}
	}
	if !slices.Equal(rideLines, []string{"her:11", "her:20"}) {
		t.Fatalf("ride lines %v", rideLines)
	}
	lines, stops := body["lines"].(map[string]any), body["stops"].(map[string]any)
	for _, id := range []string{"her:11", "her:20", "her:21"} { // the three options name 11, 20 and 21
		if l, ok := lines[id].(map[string]any); !ok || l["id"] != id || l["source"] != "her" {
			t.Errorf("line %s: %v", id, lines[id])
		}
	}
	for _, id := range []string{"her:0114", "her:2018", "her:2012", "her:0118"} {
		if st, ok := stops[id].(map[string]any); !ok || st["id"] != id {
			t.Errorf("stop %s: %v", id, stops[id])
		}
	}
	if body["walk_only"] != nil {
		t.Errorf("walk_only %v", body["walk_only"])
	}
	src := body["sources"].([]any)
	if len(src) != 1 || src[0].(map[string]any)["id"] != "her" {
		t.Errorf("sources %v", src)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/her/v2/plan?from="+herFrom+"&to="+herTo, nil))
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=60" {
		t.Errorf("Cache-Control %q", cc)
	}
}

func TestV2PlanMotisDown(t *testing.T) {
	srv, _ := motisServer(t, "plan-her.json", 500)
	s := herCity(t, srv.URL)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/her/v2/plan?from="+herFrom+"&to="+herTo, nil))
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "public, max-age=5" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if body := rec.Body.String(); !strings.Contains(body, `"itineraries":[]`) || !strings.Contains(body, `{"id":"motis","state":"down"}`) {
		t.Fatalf("body %s", body)
	}
	// A server that never answers: the timeout gives the same.
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer hang.Close()
	s = herCity(t, hang.URL)
	s.order[0].motisTimeout = 50 * time.Millisecond
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/her/v2/plan?from="+herFrom+"&to="+herTo, nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"down"`) {
		t.Fatalf("timeout: %d %s", rec.Code, rec.Body.String())
	}
}

func TestV2PlanEmptyAnswerIsNotDown(t *testing.T) {
	srv, _ := motisServer(t, "plan-her-empty.json", 200)
	s := herCity(t, srv.URL)
	code, body := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo)
	if code != 200 || len(body["itineraries"].([]any)) != 0 || len(body["sources"].([]any)) != 1 {
		t.Fatalf("%d %v", code, body)
	}
}

// The fixture is all bus: a rider without buses gets nothing, one with them gets the rides.
func TestV2PlanModes(t *testing.T) {
	srv, _ := motisServer(t, "plan-her.json", 200)
	s := herCity(t, srv.URL)
	for modes, rides := range map[string]bool{"bus": true, "metro": false, "tram,suburban": false} {
		code, body := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo+"&modes="+modes)
		its, _ := body["itineraries"].([]any)
		if code != 200 || (len(its) > 0) != rides {
			t.Errorf("modes=%s: %d, %d itineraries", modes, code, len(its))
		}
	}
}

func TestV2PlanErrors(t *testing.T) {
	srv, hits := motisServer(t, "plan-her.json", 200)
	s := herCity(t, srv.URL)
	day := time.Date(2026, 12, 5, 3, 0, 0, 0, athensLoc).Unix()
	for q, want := range map[string]string{
		"to=" + herTo:                                     "bad_from",
		"from=x,y&to=" + herTo:                            "bad_from",
		"from=" + herFrom:                                 "bad_to",
		"from=" + herFrom + "&to=91,25":                   "bad_to",
		"from=37.97,23.73&to=" + herTo:                    "outside_area",
		"from=" + herFrom + "&to=35.9,25.1":               "outside_area",
		"from=" + herFrom + "&to=" + herTo + "&after=abc": "bad_after",
		"from=" + herFrom + "&to=" + herTo + "&after=1":   "bad_after",
		"from=" + herFrom + "&to=" + herTo + "&after=" + strconv.FormatInt(day, 10): "bad_after",
		"from=" + herFrom + "&to=" + herTo + "&n=0":                                 "bad_n",
		"from=" + herFrom + "&to=" + herTo + "&n=6":                                 "bad_n",
		"from=" + herFrom + "&to=" + herTo + "&modes=boat":                          "bad_modes",
	} {
		if code, body := getBody(t, s, "/her/v2/plan?"+q); code != 400 || body["error"] != want {
			t.Errorf("%s: %d %v, want %s", q, code, body, want)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("MOTIS called %d times for bad questions", hits.Load())
	}
}

func TestV2PlanBusyAfterFourPlans(t *testing.T) {
	srv, _ := motisServer(t, "plan-her.json", 200)
	s := herCity(t, srv.URL)
	c := s.order[0]
	for range planSlots {
		c.planSem <- struct{}{}
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/her/v2/plan?from="+herFrom+"&to="+herTo, nil))
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "2" || !strings.Contains(rec.Body.String(), `"busy"`) {
		t.Fatalf("%d %q %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	<-c.planSem
	if code, _ := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo); code != 200 {
		t.Fatalf("with a free slot: %d", code)
	}
}

// Before the first model the answer keeps the §9 shape: no options, planner motis, max-age 5.
func TestV2PlanWarming(t *testing.T) {
	srv, hits := motisServer(t, "plan-her.json", 200)
	s := herCity(t, srv.URL)
	s.cities["her"].model = nil
	code, body := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo)
	its, ok := body["itineraries"].([]any)
	if code != 200 || !ok || len(its) != 0 || body["planner"] != "motis" || hits.Load() != 0 ||
		body["service_day"] != "2026-12-04" || body["last"] != false {
		t.Fatalf("%d %v", code, body)
	}
	if code, body := getBody(t, s, "/her/v2/plan?from="+herFrom+"&to="+herTo+"&n=0"); code != 400 || body["error"] != "bad_n" {
		t.Fatalf("warming, n=0: %d %v", code, body)
	}
	off := herCity(t, "")
	off.cities["her"].model = nil
	if code, body := getBody(t, off, "/her/v2/plan?from="+herFrom+"&to="+herTo); code != 404 || body["error"] != "not_found" {
		t.Fatalf("off and warming: %d %v", code, body)
	}
}
