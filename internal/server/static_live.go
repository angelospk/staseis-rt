package server

import (
	"compress/gzip"
	"net/http"
	"slices"

	"github.com/angelospk/athens-transit-rt/internal/meta"
	"github.com/angelospk/athens-transit-rt/internal/staticsite"
)

// staticMaxAge: the static line files change only with a new GTFS feed.
const staticMaxAge = 3600

// staticLinesBody is the /static/v1/lines.json body, marshalled and gzipped once and reused
// until the loaded GTFS feed or telematics line metadata changes.
type staticLinesBody struct {
	w       *world
	meta    *meta.Store
	metaVer uint64
	enc     *encoded
}

// The files of docs/CONTRACT.md static/v1, built from the loaded feed. A city without a snapshot
// release on GitHub Pages (Thessaloniki) serves them from here; Athens serves them too.
func (a *App) handleStaticLines(w http.ResponseWriter, r *http.Request) {
	wd := a.world()
	if wd == nil {
		writeJSON(w, http.StatusServiceUnavailable, minMaxAge, map[string]string{"error": "warming_up"})
		return
	}
	metaVer := a.metaLinesVersion()
	a.staticLinesMu.Lock()
	b := a.staticLines
	if b == nil || b.w != wd || b.meta != a.meta || b.metaVer != metaVer {
		out := staticsite.LinesFile{
			GTFSVersion: worldVersion(wd),
			Lines:       staticsite.LineInfos(wd.feed, a.metaLines(), wd.feed.Lines()),
		}
		enc, err := encode(gzip.NewWriter(nil), out)
		if err != nil {
			a.staticLinesMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, minMaxAge, map[string]string{"error": "internal"})
			return
		}
		b = &staticLinesBody{w: wd, meta: a.meta, metaVer: metaVer, enc: enc}
		a.staticLines = b
	}
	a.staticLinesMu.Unlock()
	serveEncoded(w, r, b.enc, staticMaxAge, false)
}

func (a *App) handleStaticLine(w http.ResponseWriter, r *http.Request) {
	wd := a.world()
	if wd == nil {
		writeJSON(w, http.StatusServiceUnavailable, minMaxAge, map[string]string{"error": "warming_up"})
		return
	}
	id := r.PathValue("file")
	if len(id) <= len(".json") || id[len(id)-len(".json"):] != ".json" {
		writeJSON(w, http.StatusNotFound, unknownMaxAge, map[string]string{"error": "not_found"})
		return
	}
	id = id[:len(id)-len(".json")]
	if !slices.Contains(wd.feed.Lines(), id) {
		writeJSON(w, http.StatusNotFound, unknownMaxAge, map[string]string{"error": "unknown_line"})
		return
	}
	writeJSON(w, http.StatusOK, staticMaxAge, staticsite.LineFileOf(wd.feed, id))
}
