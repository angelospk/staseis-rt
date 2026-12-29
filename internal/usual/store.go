package usual

import (
	"bufio"
	"bytes"
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
)

// The estimate (spec "Estimator"; thresholds from the study).
const (
	TrainDays  = 28            // a query learns from the days of its day type this far back
	MaxWaitS   = 3 * 3600      // a "next pass" further away is no pass
	MinDays    = 3             // a time needs this many days with a pass,
	MaxSpreadS = 180           // whose waits differ by at most this much (IQR),
	MinGaps    = 6             // and a headway needs this many gaps in the hour
	fileExt    = ".pass"       // day files: YYYYMMDD.pass
	magic      = "ATRTPASS1\n" // file format version
	dateLayout = "20060102"    // day file names
	maxHeader  = 8 << 20       // a larger header is a damaged file (real ones: ~0.2 MB)
	maxBlock   = 1 << 20       // so is a larger stop block (real ones: ≤ ~20 KB)
	hourS      = 3600          // seconds per hour
	minHeadway = 1             // minutes; a shorter median gap shows as 1
	// Each entry owns all decoded pass timestamps for one stop across up to 28 days.
	// Keep this small because the service has a 100 MiB Go memory limit.
	defaultSpanCacheCap = 64 // bounded LRU cap for decoded per-stop training-day spans
)

// Row is the usual service of one line and headsign at a stop now. Days is the number of
// training days with a pass within MaxWaitS. NextAt (and SpreadS, the IQR of those waits) is
// set only when the days agree; the headways are the median gap in this local hour and the
// next one, minutes.
type Row struct {
	Line, Headsign     string
	DayType            string
	Days               int
	HeadwayMin         *int
	NextHourHeadwayMin *int
	NextAt             *int64
	SpreadS            *int
}

// WriteDay writes d as dir/YYYYMMDD.pass (via a temporary file and a rename). It sorts
// d.Passes in place (by stop, key and time), so a day of passes is not held twice.
func WriteDay(dir string, d *Day) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	start, _ := dayBounds(d.Date)
	// Passes by stop, then key, then time.
	ps := d.Passes
	sort.Slice(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.Stop != b.Stop {
			return d.Stops[a.Stop] < d.Stops[b.Stop]
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.T < b.T
	})
	var stops []string
	var blocks [][]byte
	for i := 0; i < len(ps); {
		j := i
		for j < len(ps) && ps[j].Stop == ps[i].Stop {
			j++
		}
		var blk []byte
		var series [][2]int // [from, to) in ps
		for k := i; k < j; {
			l := k
			for l < j && ps[l].Key == ps[k].Key {
				l++
			}
			series = append(series, [2]int{k, l})
			k = l
		}
		blk = binary.AppendUvarint(blk, uint64(len(series)))
		for _, se := range series {
			blk = binary.AppendUvarint(blk, uint64(ps[se[0]].Key))
			blk = binary.AppendUvarint(blk, uint64(se[1]-se[0]))
			prev := start
			for _, p := range ps[se[0]:se[1]] {
				blk = binary.AppendUvarint(blk, uint64(max(p.T-prev, 0)))
				prev = max(p.T, prev)
			}
		}
		stops = append(stops, d.Stops[ps[i].Stop])
		blocks = append(blocks, blk)
		i = j
	}
	var h []byte
	h = binary.AppendUvarint(h, uint64(start))
	h = binary.AppendUvarint(h, uint64(len(d.Outages)))
	for _, o := range d.Outages {
		h = binary.AppendUvarint(h, uint64(o[0]))
		h = binary.AppendUvarint(h, uint64(o[1]))
	}
	h = binary.AppendUvarint(h, uint64(len(d.Keys)))
	for _, k := range d.Keys {
		h = appendString(h, k.Line)
		h = appendString(h, k.Headsign)
	}
	h = binary.AppendUvarint(h, uint64(len(stops)))
	for i, s := range stops {
		h = appendString(h, s)
		h = binary.AppendUvarint(h, uint64(len(blocks[i])))
	}
	var buf bytes.Buffer
	buf.WriteString(magic)
	buf.Write(binary.AppendUvarint(nil, uint64(len(h))))
	buf.Write(h)
	for _, b := range blocks {
		buf.Write(b)
	}
	path := filepath.Join(dir, d.Date.Format(dateLayout)+fileExt)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

// Store serves queries from the day files of a directory. Only each file's index and a bounded
// cache of decoded per-stop training-day spans are kept in memory.
type Store struct {
	dir string

	mu     sync.RWMutex
	days   map[time.Time]*dayFile // by service date
	intern map[string]string      // shares line, headsign and stop strings between days
	gen    atomic.Uint64          // bumped on Load, Prune, Close; invalidates cached spans

	cache *spanCache // bounded LRU cache of decoded per-stop spans

	// Counters and hooks for benchmarks and regression tests.
	diskReads   atomic.Int64 // number of dayFile.f.ReadAt calls
	onReadIndex func()       // optional test hook called off-lock before readIndex
}

type dayFile struct {
	date    time.Time
	f       *os.File
	start   int64
	outages [][2]int64
	keys    []Key
	stops   []string // sorted
	offs    []int64  // block offset of stops[i] in f; offs[len(stops)] = end
	refs    atomic.Int32
}

func (d *dayFile) acquire() {
	d.refs.Add(1)
}

func (d *dayFile) release() {
	if d.refs.Add(-1) == 0 {
		d.f.Close()
	}
}

type spanCacheKey struct {
	stop string
	date time.Time
	gen  uint64
}

type spanCacheEntry struct {
	key spanCacheKey
	val *stopSpans
}

type spanCache struct {
	mu    sync.Mutex
	cap   int
	items map[spanCacheKey]*list.Element
	order *list.List
}

func newSpanCache(cap int) *spanCache {
	return &spanCache{
		cap:   cap,
		items: make(map[spanCacheKey]*list.Element),
		order: list.New(),
	}
}

func (c *spanCache) get(k spanCacheKey) (*stopSpans, bool) {
	c.mu.Lock()
	el, ok := c.items[k]
	if ok {
		c.order.MoveToFront(el)
		val := el.Value.(*spanCacheEntry).val
		c.mu.Unlock()
		return val, true
	}
	c.mu.Unlock()
	return nil, false
}

func (c *spanCache) put(k spanCacheKey, v *stopSpans) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cap <= 0 {
		return
	}
	if el, ok := c.items[k]; ok {
		el.Value.(*spanCacheEntry).val = v
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(&spanCacheEntry{key: k, val: v})
	c.items[k] = el
	if c.order.Len() > c.cap {
		back := c.order.Back()
		if back != nil {
			c.order.Remove(back)
			delete(c.items, back.Value.(*spanCacheEntry).key)
		}
	}
}

func (c *spanCache) pruneBefore(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for el := c.order.Front(); el != nil; {
		next := el.Next()
		ent := el.Value.(*spanCacheEntry)
		if ent.key.gen < gen {
			c.order.Remove(el)
			delete(c.items, ent.key)
		}
		el = next
	}
}

func (c *spanCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[spanCacheKey]*list.Element)
	c.order.Init()
}

func (c *spanCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// OpenStore loads the index of every day file in dir (created if needed). Damaged files are
// skipped.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		dir:    dir,
		days:   map[time.Time]*dayFile{},
		intern: map[string]string{},
		cache:  newSpanCache(defaultSpanCacheCap),
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), fileExt)
		if !ok {
			continue
		}
		if d, err := time.Parse(dateLayout, name); err == nil {
			s.Load(d)
		}
	}
	return s, nil
}

// Has reports whether the day of date is loaded.
func (s *Store) Has(date time.Time) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.days[date]
	return ok
}

// Days is the number of days loaded.
func (s *Store) Days() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.days)
}

// TrainingDays is the number of loaded days a Query at now learns from: the days of its day
// type within TrainDays before its service date. 0 for a nil store.
func (s *Store) TrainingDays(now time.Time) int {
	if s == nil {
		return 0
	}
	sd := ServiceDate(now)
	typ := DayType(sd)
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for d := range s.days {
		if d.Before(sd) && !d.Before(sd.AddDate(0, 0, -TrainDays)) && DayType(d) == typ {
			n++
		}
	}
	return n
}

// Load (re)loads the day file of date. Disk reads, header parsing, and Stat run outside s.mu.
func (s *Store) Load(date time.Time) error {
	f, err := os.Open(filepath.Join(s.dir, date.Format(dateLayout)+fileExt))
	if err != nil {
		return err
	}
	if s.onReadIndex != nil {
		s.onReadIndex()
	}
	d, err := readIndex(f, date)
	if err != nil {
		f.Close()
		return fmt.Errorf("%s: %w", f.Name(), err)
	}
	old, gen := s.installDay(date, d)
	if old != nil {
		old.release()
	}
	if s.cache != nil {
		s.cache.pruneBefore(gen)
	}
	return nil
}

// installDay interns d's strings and swaps it into s.days under s.mu.Lock().
func (s *Store) installDay(date time.Time, d *dayFile) (old *dayFile, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range d.keys {
		d.keys[i].Line = s.str(d.keys[i].Line)
		d.keys[i].Headsign = s.str(d.keys[i].Headsign)
	}
	for i := range d.stops {
		d.stops[i] = s.str(d.stops[i])
	}
	old = s.days[date]
	s.days[date] = d
	gen = s.gen.Add(1)
	return old, gen
}

func (s *Store) str(v string) string {
	if w, ok := s.intern[v]; ok {
		return w
	}
	s.intern[v] = v
	return v
}

var errBad = errors.New("damaged day file")

func readIndex(f *os.File, date time.Time) (*dayFile, error) {
	br := bufio.NewReader(f)
	m := make([]byte, len(magic))
	if _, err := io.ReadFull(br, m); err != nil || string(m) != magic {
		return nil, errBad
	}
	hl, err := binary.ReadUvarint(br)
	if err != nil || hl > maxHeader {
		return nil, errBad
	}
	h := make([]byte, hl)
	if _, err := io.ReadFull(br, h); err != nil {
		return nil, errBad
	}
	r := &reader{b: h}
	d := &dayFile{date: date, f: f, start: int64(r.uv())}
	n := r.uv()
	if n > 0 && n <= uint64(len(r.b)) {
		d.outages = make([][2]int64, 0, n)
	}
	for i := uint64(0); i < n && r.ok(); i++ {
		d.outages = append(d.outages, [2]int64{int64(r.uv()), int64(r.uv())})
	}
	n = r.uv()
	if n > 0 && n <= uint64(len(r.b)) {
		d.keys = make([]Key, 0, n)
	}
	for i := uint64(0); i < n && r.ok(); i++ {
		d.keys = append(d.keys, Key{r.str(), r.str()})
	}
	n = r.uv()
	if n > 0 && n <= uint64(len(r.b)) {
		d.stops = make([]string, 0, n)
		d.offs = make([]int64, 0, n+1)
	}
	off := int64(len(magic) + len(binary.AppendUvarint(nil, hl)) + len(h))
	for i := uint64(0); i < n && r.ok(); i++ {
		d.stops = append(d.stops, r.str())
		d.offs = append(d.offs, off)
		off += int64(r.uv())
	}
	d.offs = append(d.offs, off)
	if !r.ok() || !sort.StringsAreSorted(d.stops) {
		return nil, errBad
	}
	if st, err := f.Stat(); err != nil || st.Size() != off {
		return nil, errBad
	}
	d.refs.Store(1)
	return d, nil
}

// reader decodes a header; any error sticks.
type reader struct {
	b   []byte
	err bool
}

func (r *reader) ok() bool { return !r.err }

func (r *reader) uv() uint64 {
	if r.err {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = true
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) str() string {
	n := r.uv()
	if r.err || n > uint64(len(r.b)) {
		r.err = true
		return ""
	}
	v := string(r.b[:n])
	r.b = r.b[n:]
	return v
}

// Prune drops the days before date, from memory and from disk.
func (s *Store) Prune(date time.Time) {
	s.mu.Lock()
	var removed []*dayFile
	for d, df := range s.days {
		if d.Before(date) {
			removed = append(removed, df)
			delete(s.days, d)
		}
	}
	var gen uint64
	if len(removed) > 0 {
		gen = s.gen.Add(1)
	}
	s.mu.Unlock()
	for _, df := range removed {
		os.Remove(df.f.Name())
		df.release()
	}
	if gen != 0 && s.cache != nil {
		s.cache.pruneBefore(gen)
	}
}

func (s *Store) Close() {
	s.mu.Lock()
	removed := make([]*dayFile, 0, len(s.days))
	for d, df := range s.days {
		removed = append(removed, df)
		delete(s.days, d)
	}
	s.gen.Add(1)
	s.mu.Unlock()
	for _, df := range removed {
		df.release()
	}
	if s.cache != nil {
		s.cache.clear()
	}
}

// passes reads one stop's passes of a day, by key: empty for a stop with none that day, ok
// false when its block cannot be read.
func (d *dayFile) passes(stop string, diskReads *atomic.Int64) (map[Key][]int64, bool) {
	out := map[Key][]int64{}
	i := sort.SearchStrings(d.stops, stop)
	if i == len(d.stops) || d.stops[i] != stop {
		return out, true
	}
	n := d.offs[i+1] - d.offs[i]
	if n <= 0 || n > maxBlock {
		return nil, false
	}
	b := make([]byte, n)
	if diskReads != nil {
		diskReads.Add(1)
	}
	if _, err := d.f.ReadAt(b, d.offs[i]); err != nil {
		return nil, false
	}
	r := &reader{b: b}
	ns := r.uv()
	for k := uint64(0); k < ns && r.ok(); k++ {
		ki, cnt := r.uv(), r.uv()
		if ki >= uint64(len(d.keys)) || cnt > uint64(len(r.b)) { // each time takes ≥ 1 byte
			return nil, false
		}
		ts := make([]int64, 0, cnt)
		t := d.start
		for j := uint64(0); j < cnt && r.ok(); j++ {
			t += int64(r.uv())
			ts = append(ts, t)
		}
		out[d.keys[ki]] = ts
	}
	if !r.ok() {
		return nil, false
	}
	return out, true
}

// span is one training day's passes at a stop, continued by the next day's file when there is
// one, so a lookup near DayStartH sees past it. After until nothing is known (no file):
// blind like an outage.
type span struct {
	date    time.Time
	ps      map[Key][]int64
	outages [][2]int64
	until   int64
}

// cachedSpan is the immutable, indexed form of span stored in Store.cache.
type cachedSpan struct {
	date    time.Time
	hours   [30]int64 // wallClock(date, h*hourS).Unix() for h in [DayStartH, 29]
	series  [][]int64 // parallel to stopSpans.keys; nil when key absent on this span
	outages [][2]int64
	until   int64
}

type stopSpans struct {
	keys  []Key // sorted by Line, then Headsign
	spans []*cachedSpan
}

// dayPair holds refcounted references to a training day and its optional next day.
type dayPair struct {
	df   *dayFile
	next *dayFile
}

func (p dayPair) release() {
	p.df.release()
	if p.next != nil {
		p.next.release()
	}
}

// spanOf reads the span of day df (continued by next if non-nil) at stop; ok false when df's
// block cannot be read. Safe to call without s.mu held when df and next are refcounted.
func spanOf(df, next *dayFile, stop string, diskReads *atomic.Int64) (*span, bool) {
	ps, ok := df.passes(stop, diskReads)
	if !ok {
		return nil, false
	}
	_, end := dayBounds(df.date)
	sp := &span{date: df.date, ps: ps, outages: df.outages, until: end}
	if next != nil {
		if nps, ok := next.passes(stop, diskReads); ok {
			for k, ts := range nps {
				sp.ps[k] = append(sp.ps[k], ts...)
			}
			sp.outages = append(append([][2]int64(nil), df.outages...), next.outages...)
			_, sp.until = dayBounds(next.date)
		}
	}
	return sp, true
}

// blind reports whether [from, to] is not fully seen: an outage, or past the known files.
func (sp *cachedSpan) blind(from, to int64) bool {
	if to > sp.until {
		return true
	}
	for _, o := range sp.outages {
		if o[0] <= to && from < o[1] {
			return true
		}
	}
	return false
}

func buildStopSpans(raw []*span) *stopSpans {
	keySet := make(map[Key]struct{})
	for _, sp := range raw {
		for k := range sp.ps {
			keySet[k] = struct{}{}
		}
	}
	keys := make([]Key, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Line != keys[j].Line {
			return keys[i].Line < keys[j].Line
		}
		return keys[i].Headsign < keys[j].Headsign
	})
	spans := make([]*cachedSpan, len(raw))
	for i, sp := range raw {
		cs := &cachedSpan{
			date:    sp.date,
			series:  make([][]int64, len(keys)),
			outages: sp.outages,
			until:   sp.until,
		}
		for h := DayStartH; h < len(cs.hours); h++ {
			cs.hours[h] = wallClock(sp.date, h*hourS).Unix()
		}
		for ki, k := range keys {
			cs.series[ki] = sp.ps[k]
		}
		spans[i] = cs
	}
	return &stopSpans{keys: keys, spans: spans}
}

// snapshotDays acquires refcounted references to all training days matching (sd, typ) and
// their next-day continuation files under a brief s.mu.RLock().
func (s *Store) snapshotDays(sd time.Time, typ string) ([]dayPair, uint64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	gen := s.gen.Load()
	cutoff := sd.AddDate(0, 0, -TrainDays)
	var pairs []dayPair
	for d, df := range s.days {
		if d.Before(sd) && !d.Before(cutoff) && DayType(d) == typ {
			df.acquire()
			next := s.days[d.AddDate(0, 0, 1)]
			if next != nil {
				next.acquire()
			}
			pairs = append(pairs, dayPair{df: df, next: next})
		}
	}
	return pairs, gen
}

func (s *Store) decodeStopSpans(pairs []dayPair, stop string) *stopSpans {
	var raw []*span
	for _, p := range pairs {
		sp, ok := spanOf(p.df, p.next, stop, &s.diskReads)
		p.release()
		if !ok {
			continue // unreadable: not a day without buses
		}
		raw = append(raw, sp)
	}
	return buildStopSpans(raw)
}

// Query is the usual service at a stop at now, from the earlier days of the same day type
// (TrainDays back). Only lines with a headway or a next time are listed, by line and headsign.
func (s *Store) Query(stop string, now time.Time) []Row {
	lt := now.In(gtfs.Athens)
	sd := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, time.UTC)
	qs := lt.Hour()*3600 + lt.Minute()*60 + lt.Second()
	if lt.Hour() < DayStartH {
		sd = sd.AddDate(0, 0, -1)
		qs += 24 * 3600
	}
	typ := DayType(sd)
	hour := qs / hourS

	var entry *stopSpans
	if s.cache != nil {
		key := spanCacheKey{stop: stop, date: sd, gen: s.gen.Load()}
		entry, _ = s.cache.get(key)
	}
	if entry == nil {
		pairs, gen := s.snapshotDays(sd, typ)
		entry = s.decodeStopSpans(pairs, stop)
		if s.cache != nil && s.gen.Load() == gen {
			s.cache.put(spanCacheKey{stop: stop, date: sd, gen: gen}, entry)
		}
	}
	return queryFromSpans(entry, typ, now, qs, hour)
}

// queryUncached decodes spans directly from disk without reading or writing s.cache.
// Used by tests to verify byte-for-byte equivalence with cached Query results.
func (s *Store) queryUncached(stop string, now time.Time) []Row {
	sd := ServiceDate(now)
	typ := DayType(sd)
	qs := wallSecs(now)
	hour := qs / hourS
	pairs, _ := s.snapshotDays(sd, typ)
	entry := s.decodeStopSpans(pairs, stop)
	return queryFromSpans(entry, typ, now, qs, hour)
}

func queryFromSpans(entry *stopSpans, typ string, now time.Time, qs, hour int) []Row {
	if len(entry.keys) == 0 {
		return nil
	}
	rem := int64(qs - hour*hourS)
	var out []Row
	var waitsArr [32]int64
	var curArr [128]int64
	var nextArr [128]int64
	waits := waitsArr[:0]
	curGaps := curArr[:0]
	nextGaps := nextArr[:0]
	for ki, k := range entry.keys {
		usable := 0
		waits = waits[:0]
		curGaps = curGaps[:0]
		nextGaps = nextGaps[:0]
		for _, sp := range entry.spans {
			h0, h1, h2 := sp.hours[hour], sp.hours[hour+1], sp.hours[hour+2]
			q := h0 + rem
			ts := sp.series[ki]
			i := lowerBound(ts, q)
			if i < len(ts) && ts[i]-q <= MaxWaitS {
				if !sp.blind(q, ts[i]) {
					usable++
					waits = append(waits, ts[i]-q)
				}
			} else if !sp.blind(q, q+MaxWaitS) {
				usable++
			}
			curGaps = appendGaps(curGaps, sp, ts, h0, h1)
			nextGaps = appendGaps(nextGaps, sp, ts, h1, h2)
		}
		r := Row{
			Line:               k.Line,
			Headsign:           k.Headsign,
			DayType:            typ,
			Days:               len(waits),
			HeadwayMin:         headwayInt64(curGaps),
			NextHourHeadwayMin: headwayInt64(nextGaps),
		}
		if len(waits) >= MinDays && 2*len(waits) > usable {
			slices.Sort(waits)
			if spread := quantileInt64(waits, 0.75) - quantileInt64(waits, 0.25); spread <= MaxSpreadS {
				at := now.Unix() + int64(math.Round(quantileInt64(waits, 0.5)))
				sp := int(math.Round(spread))
				r.NextAt, r.SpreadS = &at, &sp
			}
		}
		if r.HeadwayMin != nil || r.NextAt != nil {
			out = append(out, r)
		}
	}
	return out
}

func lowerBound(ts []int64, target int64) int {
	lo, hi := 0, len(ts)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if ts[mid] < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// appendGaps appends the gaps after each pass in [from, to) of one span, up to MaxWaitS,
// outages left out.
func appendGaps(out []int64, sp *cachedSpan, ts []int64, from, to int64) []int64 {
	for i := lowerBound(ts, from); i+1 < len(ts) && ts[i] < to; i++ {
		if g := ts[i+1] - ts[i]; g <= MaxWaitS && !sp.blind(ts[i], ts[i+1]) {
			out = append(out, g)
		}
	}
	return out
}

func headwayInt64(gaps []int64) *int {
	if len(gaps) < MinGaps {
		return nil
	}
	slices.Sort(gaps)
	m := max(int(math.Round(quantileInt64(gaps, 0.5)/60)), minHeadway)
	return &m
}

// quantileInt64 of sorted values, linear between ranks (as numpy's default).
func quantileInt64(v []int64, p float64) float64 {
	pos := p * float64(len(v)-1)
	lo := int(math.Floor(pos))
	if lo+1 >= len(v) {
		return float64(v[len(v)-1])
	}
	return float64(v[lo]) + (pos-float64(lo))*float64(v[lo+1]-v[lo])
}
