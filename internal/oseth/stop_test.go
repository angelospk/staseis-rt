package oseth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStopTripsOnlyMonitored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.EscapedPath() != "/el/telematics-api/stop/61%2F8/timetable" || q.Get("language") != "el" || q.Get("date") != "06/11/2026 10:00:00" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		io.WriteString(w, `{"status_code":200,"data":{"id":"61/8","trips":[
			{"id":"T1","route":{"id":"R1"},"shapeId":23,"arrivalInMinutes":0,"delay":0,"monitored":false,"vehicle":{"id":"0104"}},
			{"id":"T2","route":{"id":"R2"},"shapeId":"24","arrivalInMinutes":"3","delay":999,"monitored":true,"vehicle":{"id":"0105"}},
			{"id":123,"route":{"id":"R1"},"shapeId":23,"arrivalInMinutes":0,"monitored":true,"vehicle":{"id":106}},
			{"id":"T3","route":{"id":"R1"},"shapeId":23,"arrivalInMinutes":1,"monitored":true,"vehicle":null},
			{"id":"T4","route":{"id":"R1"},"shapeId":23,"monitored":true,"vehicle":{"id":107}},
			{"id":"T5","route":{"id":"R1"},"shapeId":23,"arrivalInMinutes":-1,"monitored":true,"vehicle":{"id":108}},
			{"id":"T7","route":{"id":"R1"},"shapeId":23,"arrivalInMinutes":1,"monitored":true,"vehicle":{"id":true}},
			{"id":"T6","route":{"id":"R1"},"shapeId":23,"arrivalInMinutes":1,"monitored":"false","vehicle":{"id":109}}
		]}}`)
	}))
	defer srv.Close()
	c := New(srv.URL+"/el/telematics-api", 1)
	got, err := c.StopTrips(t.Context(), "61/8", t0)
	if err != nil || len(got) != 2 || got[0] != (StopTrip{"T2", "R2", "24", "105", 3}) || got[1] != (StopTrip{"123", "R1", "23", "106", 0}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestStopTripsShareRouteBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status_code":200,"data":{"vehicles":[],"trips":[]}}`)
	}))
	defer srv.Close()
	c := New(srv.URL, 0.1)
	if _, err := c.RouteVehicles(t.Context(), "r", "s"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.StopTrips(ctx, "S", t0); !errors.Is(err, context.DeadlineExceeded) || c.Requests() != 1 || c.Errors() != 0 {
		t.Fatalf("stop bypassed route pacer: requests=%d errors=%d err=%v", c.Requests(), c.Errors(), err)
	}
}

func TestStopTripsRejectBadAnswers(t *testing.T) {
	for _, test := range []struct {
		code int
		body string
	}{
		{200, `{"status_code":500,"error":"down"}`},
		{200, `{"status_code":200,"data":{"id":"wrong","trips":[]}}`},
		{200, `{"status_code":200,"data":{}}`},
		{429, "busy"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(test.code)
			io.WriteString(w, test.body)
		}))
		c := New(srv.URL, 1)
		_, err := c.StopTrips(t.Context(), "S", t0)
		srv.Close()
		if err == nil || c.Errors() != 1 || c.LastError() == "" || c.Pacer.Stopped() != (test.code == 429) {
			t.Errorf("accepted %+v or missed backoff: %v", test, err)
		}
	}
}
