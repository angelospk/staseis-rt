package motis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/plan"
)

const maxBody = 16 << 20

// Client asks a MOTIS 2 server (Base, e.g. http://127.0.0.1:8080) for plans. The context of each
// call sets its timeout.
type Client struct {
	Base string
	HTTP *http.Client // nil: http.DefaultClient
}

// Query is one plan question. With ArriveBy, Time is the latest arrival.
type Query struct {
	From, To plan.LatLon
	Time     time.Time
	N        int
	ArriveBy bool
	// RoutedTransfers: changes between stops along OSM streets (staseis-rt#216). Off, MOTIS links
	// stops within 100 m (and stops of the same name), and a change from a stop takes at least the
	// stop's own change time from transfers.txt (the Athens metro interchanges, 3-5 min).
	RoutedTransfers bool
	// Modes is MOTIS' transitModes, a comma list ("": all).
	Modes string
}

func ll(p plan.LatLon) string {
	return strconv.FormatFloat(p.Lat, 'f', -1, 64) + "," + strconv.FormatFloat(p.Lon, 'f', -1, 64)
}

// Plan calls GET <Base>/api/v6/plan. A nil Client or an empty Base is an error (MOTIS is off).
func (c *Client) Plan(ctx context.Context, q Query) (*Response, error) {
	if c == nil || c.Base == "" {
		return nil, errors.New("motis: not configured")
	}
	v := url.Values{}
	v.Set("fromPlace", ll(q.From))
	v.Set("toPlace", ll(q.To))
	v.Set("time", q.Time.UTC().Format(time.RFC3339))
	if q.Modes != "" {
		v.Set("transitModes", q.Modes)
	}
	if q.N > 0 {
		v.Set("numItineraries", strconv.Itoa(q.N))
	}
	if q.ArriveBy {
		v.Set("arriveBy", "true")
	}
	v.Set("maxTransfers", "3") // contract §9: at most 3 changes
	v.Set("maxPreTransitTime", "900")
	v.Set("maxPostTransitTime", "900")
	// staseis-rt#216. A routed transfer has no floor of its own: 2 min, as a change at the same
	// stop (config default_transfer_time). 1.33 m/s (4.8 km/h, the OpenTripPlanner default) for
	// the walks to and from the stops (and a walk-only answer): at the default 1.2 m/s, with each
	// walk rounded up to whole minutes, MOTIS missed buses a person makes.
	if q.RoutedTransfers {
		v.Set("useRoutedTransfers", "true")
	}
	v.Set("minTransferTime", "2")
	v.Set("pedestrianSpeed", "1.33")
	query := v.Encode()
	// hide: an error must not carry the query, which holds the user's points (the callers log it).
	hide := func(err error) error {
		return errors.New("motis: " + strings.ReplaceAll(err.Error(), query, "<query>"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.Base, "/")+"/api/v6/plan?"+query, nil)
	if err != nil {
		return nil, hide(err)
	}
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("motis: %w", ctx.Err())
		}
		return nil, hide(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("motis: HTTP %d", resp.StatusCode)
	}
	var out Response
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil {
		return nil, fmt.Errorf("motis: decode: %w", err)
	}
	return &out, nil
}
