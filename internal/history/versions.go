package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/match"
)

// Versions joins CSV stamps to the current public version. Outside Athens,
// and for a history without provenance, the default is exact matching.
type Versions struct {
	Public    string
	aliases   map[string]map[string]bool // exact stamp -> suspensions in that snapshot
	ambiguous bool
}

func (v Versions) Matches(stamp string) bool {
	_, ok := v.aliases[stamp]
	return !v.ambiguous && stamp != "" && (stamp == v.Public || ok)
}

// Closed identifies stops that cannot be inferred from a historical crossing.
func (v Versions) Closed(stamp string) map[string]bool { return v.aliases[stamp] }

// The CSV has no fingerprint. Keep the public stamp intact and remember the
// snapshots actually installed beside the archives, never inferring equivalence
// from a date prefix. The Athens server is the sole writer; replay is read-only.
type observation struct {
	ID     string
	Closed map[string]bool
}

// AthensVersions compares the loaded feed with previously observed versions.
// Only SetFeed records; offline commands never change the history directory.
// Even on an error, the returned policy is usable: exact-only unless a known
// collision requires excluding that stamp as well.
func AthensVersions(dir string, f *gtfs.Feed, public string, record bool) (Versions, error) {
	exact := Versions{Public: public}
	lm, err := http.ParseTime(f.Meta.LastModified)
	if err != nil || f.Version() != public || len(public) > 256 {
		return exact, nil
	}
	path := filepath.Join(dir, ".athens-v1", lm.In(gtfs.Athens).Format(time.DateOnly)+".jsonl")
	journal, readErr := readObservationJournal(path, f.Meta.LastModified)
	current, known := journal.seen[public]
	exact.ambiguous = known && current.ID == ""
	if f.Meta.Size <= 0 || len(f.Trips) == 0 {
		return exact, readErr
	}
	id, err := identity(f)
	if err != nil {
		return exact, err
	}
	exact.ambiguous = known && current.ID != id // decide before any early return
	if readErr != nil {
		return exact, fmt.Errorf("observation journal %s: %w", filepath.Base(path), readErr)
	}
	repair := journal.partial || journal.needsNewline
	if repair && !record {
		return exact, fmt.Errorf("observation journal %s: incomplete final line", filepath.Base(path))
	}
	var add *observation
	if !known || current.ID != "" && current.ID != id {
		add = &observation{id, f.Meta.StopSuspensions}
	}
	if record && (repair || add != nil) {
		if err := journal.write(path, add); err != nil {
			return exact, fmt.Errorf("write observation journal %s: %w", filepath.Base(path), err)
		}
	}
	if exact.ambiguous {
		return exact, nil
	}
	v := Versions{Public: public, aliases: map[string]map[string]bool{}}
	for stamp, o := range journal.seen {
		if o.ID == id && stamp != public {
			v.aliases[stamp] = o.Closed
		}
	}
	return v, nil
}

// Match metres are along the shape only when snapping succeeded. Include
// fallback lines, not just shape IDs. An interior stop can disappear without
// changing the line; a terminal change, lost trip or changed source cannot.
func identity(f *gtfs.Feed) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, x := range []any{f.Meta.ETag, f.Meta.LastModified, f.Meta.Size, f.Shapes, f.Routes, f.Services, f.Exceptions} {
		if err := enc.Encode(x); err != nil {
			return "", err
		}
	}
	m := match.New(f, nil, match.Greedy)
	for i := range f.Trips {
		t := &f.Trips[i]
		g := m.Geometry(t)
		if g == nil || len(g.StopAlong) < 2 {
			return "", fmt.Errorf("no geometry for %q", t.ID)
		}
		last := f.NumStops(t) - 1
		if err := enc.Encode([]any{t.ID, t.Route, t.Service, t.Shape, t.Dir, f.Headsign(t), f.Start(t), f.End(t),
			f.Stops[f.StopTime(t, 0).Stop].ID, f.Stops[f.StopTime(t, last).Stop].ID,
			g.FromShape, g.StopAlong[0], g.StopAlong[last]}); err != nil {
			return "", err
		}
		if !g.FromShape {
			if err := enc.Encode(g.Line.XY); err != nil {
				return "", err
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
