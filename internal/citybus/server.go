package citybus

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/history"
	"github.com/angelospk/athens-transit-rt/internal/motis"
)

// Config is the citybus kind of `atrt serve --city citybus`.
type Config struct {
	StateDir string
	Cities   []string // ids of Cities, in any order; served in the order of Cities
	// CollectorSocket makes this process the single citybus.gr poller and publishes raw boards
	// over a local Unix socket. SourceSocket makes it an API follower of that collector.
	CollectorSocket string
	SourceSocket    string
	// Fix history (off when HistoryMaxBytes is 0): one writer for every city, in
	// <state>/history (rt#142).
	HistoryMaxBytes int64
	HistoryKeep     time.Duration
	// ExportToken is the bearer token of GET /{city}/internal/plan-gtfs.zip, the planner input
	// as GTFS ("" = the endpoint is 404). Never logged.
	ExportToken string
	// MOTIS plans /{city}/v2/plan (docs/CONTRACT.md §9); MotisURL "" = the route is off (404).
	MotisURL     string
	MotisTimeout time.Duration // 0 = motis.DefaultTimeout
}

// ParseCities reads --cities: "all", or codes or slugs separated by commas. The output is always
// the codes, deduplicated after mapping.
func ParseCities(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if s == "all" {
		out := make([]string, len(Cities))
		for i, c := range Cities {
			out[i] = c.ID
		}
		return out, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, x := range strings.Split(s, ",") {
		x = strings.TrimSpace(x)
		if x == "" {
			continue
		}
		conf, ok := confOf(x)
		if !ok {
			return nil, fmt.Errorf("unknown citybus city %q", x)
		}
		if seen[conf.ID] {
			continue
		}
		seen[conf.ID] = true
		out = append(out, conf.ID)
	}
	if len(out) == 0 {
		return nil, errors.New("no citybus city given (--cities all or a list)")
	}
	return out, nil
}

// confOf: a city by its code or its slug.
func confOf(id string) (Conf, bool) {
	for _, c := range Cities {
		if c.ID == id || c.Slug == id {
			return c, true
		}
	}
	return Conf{}, false
}

// Service is every enabled citybus city behind one HTTP handler.
type Service struct {
	cities          map[string]*City
	order           []*City
	log             *slog.Logger
	hist            *history.Writer         // the one fix history of every city; nil = off
	histDir         string                  // the directory of that history
	exports         map[string]http.Handler // GET /{city}/internal/plan-gtfs.zip of each city
	collectorSocket string
	sourceSocket    string
}

// New builds the cities; Run starts their rotations.
func New(cfg Config, log *slog.Logger) (*Service, error) {
	hc := &http.Client{Timeout: 20 * time.Second}
	s := &Service{cities: map[string]*City{}, log: log, exports: map[string]http.Handler{}, collectorSocket: cfg.CollectorSocket, sourceSocket: cfg.SourceSocket}
	if cfg.HistoryMaxBytes > 0 {
		h, err := history.Open(filepath.Join(cfg.StateDir, "history"), cfg.HistoryMaxBytes, cfg.HistoryKeep, time.Now, log)
		if err != nil {
			return nil, err
		}
		s.hist, s.histDir = h, filepath.Join(cfg.StateDir, "history")
	}
	for _, conf := range Cities {
		on := false
		for _, id := range cfg.Cities {
			on = on || id == conf.ID
		}
		if !on {
			continue
		}
		c, err := newCity(conf, newClient(conf.Sub, hc), cfg.StateDir, log)
		if err != nil {
			if s.hist != nil {
				s.hist.Close()
			}
			return nil, err
		}
		c.hist = s.hist
		if cfg.MotisURL != "" {
			c.motis = &motis.Client{Base: cfg.MotisURL, HTTP: &http.Client{}}
			c.motisTimeout = cfg.MotisTimeout
		}
		s.cities[conf.ID] = c
		s.exports[conf.ID] = c.planExportHandler(cfg.ExportToken)
		s.order = append(s.order, c)
	}
	return s, nil
}

// close saves every city's run log and ends the fix history. Safe to call twice.
func (s *Service) close() {
	if s.sourceSocket == "" {
		for _, c := range s.order {
			c.flush()
		}
	}
	if s.hist != nil {
		s.hist.Close()
	}
}

// Run serves HTTP on listen and rotates every city until ctx ends.
func (s *Service) Run(ctx context.Context, listen string) error {
	if s.sourceSocket != "" {
		return s.runFollower(ctx, listen)
	}
	var stream *boardStream
	if s.collectorSocket != "" {
		stream = newBoardStream(s.streamSnapshot)
		for _, c := range s.order {
			c := c
			c.boardSink = func(seq uint64, b Board) {
				stream.publish(streamEvent{City: c.Conf.ID, Seq: seq, Board: b})
			}
		}
	}
	return s.runLocal(ctx, listen, stream)
}

func (s *Service) runLocal(ctx context.Context, listen string, stream *boardStream) error {
	var wg sync.WaitGroup
	for _, c := range s.order {
		wg.Add(1)
		go func() { defer wg.Done(); c.rotate(ctx) }()
	}
	if s.hist != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.dailyStats(ctx, s.histDir) }()
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	if stream != nil {
		go func() {
			if err := stream.serve(ctx, s.collectorSocket); err != nil && ctx.Err() == nil {
				s.log.Error("collector stream stopped", "err", err)
			}
		}()
	}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sh)
	}()
	ids := make([]string, len(s.order))
	for i, c := range s.order {
		ids[i] = c.Conf.ID
	}
	s.log.Info("citybus serving", "listen", listen, "cities", strings.Join(ids, ","))
	err = srv.Serve(ln)
	wg.Wait()
	s.close() // after the rotations: no board writes to a closed history
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// runFollower loads only local static models and rebuilds live state from the collector. It never
// starts an upstream rotation and therefore cannot add citybus.gr traffic during a deploy.
func (s *Service) runFollower(ctx context.Context, listen string) error {
	for _, c := range s.order {
		c.loadMu.Lock()
		fresh, err := c.loadDiskLocked(ctx)
		c.loadMu.Unlock()
		if err != nil || !fresh && !c.ready() {
			if err == nil {
				err = errors.New("static.json missing")
			}
			return fmt.Errorf("load %s for collector follower: %w", c.Conf.ID, err)
		}
	}
	go s.followStream(ctx, s.sourceSocket)
	return s.runHTTPOnly(ctx, listen)
}

func (s *Service) runHTTPOnly(ctx context.Context, listen string) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sh)
	}()
	s.log.Info("citybus API follower serving", "listen", listen, "collector", s.sourceSocket)
	err = srv.Serve(ln)
	s.close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// encoded is one response body, raw and gzipped, with their ETags.
type encoded struct {
	raw, gz      []byte
	etag, gzETag string
}

var gzipPool = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return zw
}}

// gzipWriter compresses a response body (handlers never set Content-Length).
type gzipWriter struct {
	http.ResponseWriter
	zw *gzip.Writer
}

func (g *gzipWriter) Write(b []byte) (int, error) { return g.zw.Write(b) }

// Unwrap lets http.ResponseController reach the connection (read deadlines, flushing).
func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// acceptsGzip reports whether an Accept-Encoding header allows gzip (q > 0 for gzip or *).
func acceptsGzip(header string) bool {
	star := false
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != "*" {
			continue
		}
		ok := true
		if k, v, found := strings.Cut(strings.TrimSpace(params), "="); found && strings.TrimSpace(k) == "q" {
			q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			ok = err == nil && q > 0
		}
		if name == "gzip" {
			return ok
		}
		star = ok
	}
	return star
}

// etagMatch implements If-None-Match's weak comparison ("*", lists, W/ prefixes).
func etagMatch(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == "*" || t == etag {
			return true
		}
	}
	return false
}

// encode marshals v and gzips it with zw.
func encode(zw *gzip.Writer, v any) (*encoded, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw.Reset(&buf)
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	h := hex.EncodeToString(sum[:8])
	return &encoded{raw: raw, gz: buf.Bytes(), etag: `"` + h + `"`, gzETag: `"` + h + `-gz"`}, nil
}

func encodeCatalog(v any) (*encoded, error) {
	zw := gzip.NewWriter(nil)
	return encode(zw, v)
}

// serveEncoded writes prebuilt bytes, gzipped when the client accepts it (Service.ServeHTTP does
// not compress these paths again). With withETag, the body's strong ETag is set and a matching
// If-None-Match gets 304.
func serveEncoded(w http.ResponseWriter, r *http.Request, e *encoded, maxAge int, withETag bool) {
	body, etag := e.raw, e.etag
	gz := acceptsGzip(r.Header.Get("Accept-Encoding"))
	if gz {
		body, etag = e.gz, e.gzETag
	}
	h := w.Header()
	h.Set("Cache-Control", "public, max-age="+strconv.Itoa(maxAge))
	if withETag {
		h.Set("ETag", etag)
		if etagMatch(strings.Join(r.Header.Values("If-None-Match"), ","), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	if gz {
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

func isPreEncodedCityPath(subpath string) bool {
	switch subpath {
	case "/static/v1/lines.json", "/v2/lines", "/v2/stops":
		return true
	}
	return reStaticLine.MatchString(subpath) || reV2Line.MatchString(subpath) || reV1Tile.MatchString(subpath)
}

func writeJSON(w http.ResponseWriter, body any, status, maxAge int) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "public, max-age="+strconv.Itoa(maxAge))
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, code string, status int) {
	maxAge := 5
	if status == http.StatusNotFound {
		maxAge = 60
	}
	writeJSON(w, obj{"error": code}, status, maxAge)
}

func ok(w http.ResponseWriter, body obj, code string, maxAge int) {
	if body == nil {
		writeErr(w, code, http.StatusNotFound)
		return
	}
	writeJSON(w, body, http.StatusOK, maxAge)
}

var cityPath = regexp.MustCompile(`^/([a-z]+)(/.*)$`)

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "Date")
	h.Add("Vary", "Accept-Encoding")
	switch r.Method {
	case http.MethodOptions:
		h.Set("Access-Control-Allow-Methods", "GET")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet, http.MethodHead:
	default:
		writeErr(w, "method_not_allowed", http.StatusMethodNotAllowed)
		return
	}
	path := r.URL.Path
	m := cityPath.FindStringSubmatch(path)
	if m != nil && s.cities[m[1]] != nil && m[2] == planExportPath {
		if exp := s.exports[m[1]]; exp != nil {
			exp.ServeHTTP(w, r)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}
	preEncoded := m != nil && s.cities[m[1]] != nil && isPreEncodedCityPath(m[2])
	if r.Method == http.MethodGet && !preEncoded && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		zw := gzipPool.Get().(*gzip.Writer)
		zw.Reset(w)
		h.Set("Content-Encoding", "gzip")
		w = &gzipWriter{ResponseWriter: w, zw: zw}
		defer func() {
			zw.Close()
			gzipPool.Put(zw)
		}()
	}
	if path == "/readyz" {
		h.Set("Cache-Control", "no-store")
		ready := s.readyForHandoff()
		status := http.StatusOK
		if !ready {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, obj{"ready": ready}, status, 0)
		return
	}
	if path == "/" || path == "/debug" {
		var all []obj
		for _, c := range s.order {
			all = append(all, c.debug())
		}
		writeJSON(w, obj{"cities": all}, http.StatusOK, 0)
		return
	}
	if path == "/v1/cities" {
		var list []obj
		for _, c := range s.order {
			list = append(list, obj{"id": c.Conf.ID, "slug": c.Conf.Slug, "name": c.Conf.Name, "ready": c.ready()})
		}
		writeJSON(w, obj{"cities": list}, http.StatusOK, 60)
		return
	}
	if m == nil || s.cities[m[1]] == nil {
		writeErr(w, "unknown_city", http.StatusNotFound)
		return
	}
	defer func() {
		if e := recover(); e != nil {
			s.log.Error("panic", "path", path, "err", e)
			writeErr(w, "internal", http.StatusInternalServerError)
		}
	}()
	s.cities[m[1]].route(w, r, m[2])
}

func (s *Service) readyForHandoff() bool {
	now := time.Now().Unix()
	for _, c := range s.order {
		c.mu.Lock()
		ready := c.model != nil && c.boarded
		if s.sourceSocket != "" && (c.collectorAt == 0 || now-c.collectorAt > MaxAge) {
			ready = false
		}
		c.mu.Unlock()
		if !ready {
			return false
		}
	}
	return len(s.order) > 0
}

var (
	reStaticLine   = regexp.MustCompile(`^/static/v1/lines/([^/]+)\.json$`)
	reStatsDay     = regexp.MustCompile(`^/v1/stats/days/([^/]+)$`)
	reV2LineVeh    = regexp.MustCompile(`^/v2/lines/([^/]+)/vehicles$`)
	reV2Line       = regexp.MustCompile(`^/v2/lines/([^/]+)$`)
	reV2Stop       = regexp.MustCompile(`^/v2/stops/([^/]+)$`)
	reV2Run        = regexp.MustCompile(`^/v2/runs/([^/]+)$`)
	reV1Schedule   = regexp.MustCompile(`^/v1/lines/([^/]+)/schedule$`)
	reV1Line       = regexp.MustCompile(`^/v1/lines/([^/]+)$`)
	reV1Stop       = regexp.MustCompile(`^/v1/stops/([^/]+)$`)
	reV1Tile       = regexp.MustCompile(`^/v1/vehicles/tiles/(9|13)/(\d+)/(\d+)$`)
	errUnknownPath = errors.New("not_found")
)

func dec(s string) string {
	if d, err := url.PathUnescape(s); err == nil {
		return d
	}
	return s
}

func (c *City) route(w http.ResponseWriter, r *http.Request, path string) {
	if c.statsRoute(w, path) {
		return // the stats files are written by the service, not by the model
	}
	switch path {
	case "/v1/status":
		writeJSON(w, c.status(), http.StatusOK, 10)
		return
	case "/v1/health":
		writeJSON(w, c.healthReport(), http.StatusOK, 60)
		return
	case "/debug":
		writeJSON(w, c.debug(), http.StatusOK, 0)
		return
	}
	if path == "/v2/plan" {
		if c.motis == nil {
			writeErr(w, "not_found", http.StatusNotFound) // MOTIS is off: no planner here
		} else {
			c.v2Plan(w, r) // answers its own warming-up shape (§9)
		}
		return
	}
	if !c.ready() {
		if strings.HasPrefix(path, "/v2/") {
			c.mu.Lock()
			src := c.sourcesLocked()
			c.mu.Unlock()
			writeJSON(w, obj{"sources": src, "lines": []any{}, "stops": []any{}}, http.StatusOK, 5)
			return
		}
		writeErr(w, "warming_up", http.StatusServiceUnavailable)
		return
	}
	// Before the first stop board the live buses are unknown: vehicle lists answer warming_up (v1)
	// or carry the warming_up Source (v2), and nothing with that Source is cached long (#185).
	warm := c.warm()
	age := func(n int) int {
		if !warm {
			return min(n, 5)
		}
		return n
	}
	var m []string
	match := func(re *regexp.Regexp) bool { m = re.FindStringSubmatch(path); return m != nil }
	switch {
	case path == "/static/v1/lines.json":
		c.serveStaticLines(w, r)
	case match(reStaticLine):
		c.serveStaticLine(w, r, dec(m[1]))
	case path == "/v2/lines":
		c.serveV2Lines(w, r)
	case path == "/v2/stops":
		c.serveV2Stops(w, r)
	case match(reV2LineVeh):
		ok(w, c.v2LineVehicles(dec(m[1])), "unknown_line", 5)
	case match(reV2Line):
		c.serveV2LineDetail(w, r, dec(m[1]))
	case match(reV2Stop):
		ok(w, c.v2StopBoard(dec(m[1])), "unknown_stop", age(15))
	case match(reV2Run):
		ok(w, c.v2Run(dec(m[1])), "unknown_run", age(15))
	case path == "/v2/alerts":
		writeJSON(w, obj{"alerts": []any{}, "updated_at": c.unix()}, http.StatusOK, 300)
	case match(reV1Schedule):
		body, maxAge := c.schedule(dec(m[1]))
		ok(w, body, "unknown_line", maxAge)
	case !warm && (match(reV1Line) || match(reV1Tile)):
		writeErr(w, "warming_up", http.StatusServiceUnavailable)
	case match(reV1Line):
		ok(w, c.v1Line(dec(m[1])), "unknown_line", 5)
	case match(reV1Stop):
		ok(w, c.v1StopBoard(dec(m[1])), "unknown_stop", 15)
	case match(reV1Tile):
		z, _ := strconv.Atoi(m[1])
		x, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		c.serveTile(w, r, z, x, y)
	default:
		writeErr(w, errUnknownPath.Error(), http.StatusNotFound)
	}
}
