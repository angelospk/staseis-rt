package citybus

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/gtfsout"
	"github.com/angelospk/athens-transit-rt/internal/plan"
)

func exportRequest(s http.Handler, path, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestPlanExportServesTheCityAsGTFS(t *testing.T) {
	c := testCity(t, &fake{}, t.TempDir())
	s := serviceWith(t, c)
	s.exports = map[string]http.Handler{c.Conf.ID: c.planExportHandler("s3cret")}
	// 2026-12-02 is a Wednesday; the model has trips for Wednesday and Thursday.
	c.now = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, athensLoc) }
	path := "/t/internal/plan-gtfs.zip"

	if rec := exportRequest(s, path, "Bearer s3cret"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no model yet: %d", rec.Code)
	}
	c.model = planModel()
	rec := exportRequest(s, path, "Bearer s3cret")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("code %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	zp := filepath.Join(t.TempDir(), "plan.zip")
	if err := os.WriteFile(zp, rec.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := gtfs.LoadZip(zp, gtfs.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Trips) == 0 || f.TripIndex("t:run:1:2026-12-02") < 0 || f.TripIndex("t:run:2:2026-12-03") < 0 {
		t.Fatalf("trips %d", len(f.Trips))
	}
	if s := f.Stops[f.StopIndex("t:A")]; s.Name != "SA" {
		t.Fatalf("stop name %q", s.Name)
	}
}

func TestPlanExportIs404WithoutAToken(t *testing.T) {
	c := testCity(t, &fake{}, t.TempDir())
	c.model = planModel()
	s := serviceWith(t, c)
	for _, auth := range []string{"", "Bearer ", "Bearer x"} {
		if rec := exportRequest(s, "/t/internal/plan-gtfs.zip", auth); rec.Code != 404 || rec.Body.Len() != 0 {
			t.Fatalf("auth %q: %d %q", auth, rec.Code, rec.Body.String())
		}
	}
}

// TestExportRealCities writes the export of every city of a directory of <slug>/static.json files
// (CITYBUS_STATIC_DIR) and logs its counts. It is a check on real data, not a unit test.
func TestExportRealCities(t *testing.T) {
	dir := os.Getenv("CITYBUS_STATIC_DIR")
	if dir == "" {
		t.Skip("CITYBUS_STATIC_DIR not set")
	}
	for _, conf := range Cities {
		b, err := os.ReadFile(filepath.Join(dir, conf.Slug, "static.json"))
		if err != nil {
			t.Errorf("%s: %v", conf.Slug, err)
			continue
		}
		var raw RawCity
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Errorf("%s: %v", conf.Slug, err)
			continue
		}
		m := buildModel(&raw)
		var days []*plan.Input
		for _, date := range []string{"2026-12-07", "2026-12-08"} {
			in, _, err := planInput(m, conf.ID, date)
			if err != nil {
				t.Fatalf("%s %s: %v", conf.Slug, date, err)
			}
			days = append(days, in)
		}
		var buf bytes.Buffer
		n, err := gtfsout.Write(&buf, planExportFeed(m, conf), days...)
		if err != nil {
			t.Fatalf("%s: %v", conf.Slug, err)
		}
		t.Logf("%s: %+v bytes=%d", conf.Slug, n, buf.Len())
		if n.Trips == 0 {
			t.Errorf("%s: no trip written", conf.Slug)
		}
	}
}
