package citybus

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoardStreamSendsSnapshotThenEvents(t *testing.T) {
	m := buildModel(lineRaw())
	now := time.Unix(50_000, 0)
	c := &City{Conf: Conf{ID: "her"}, model: m, live: newLiveCity(m), now: func() time.Time { return now }, boardsLog: newBoardLog(func() time.Time { return now })}
	s := &Service{cities: map[string]*City{"her": c}, order: []*City{c}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	socket := filepath.Join(t.TempDir(), "collector.sock")
	h := newBoardStream(s.streamSnapshot)
	c.boardSink = func(seq uint64, b Board) { h.publish(streamEvent{City: "her", Seq: seq, Board: b}) }
	go func() { _ = h.serve(ctx, socket) }()
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	b1 := Board{Stop: "C", At: now.Unix(), Rows: []LiveRow{row("10", "35.3", "25.11", 2, "v1")}}
	c.mu.Lock()
	c.applyBoardLocked(b1, true)
	c.mu.Unlock()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	dec := json.NewDecoder(bufio.NewReader(conn))
	var hello streamMessage
	if err := dec.Decode(&hello); err != nil {
		t.Fatal(err)
	}
	if hello.Type != "hello" || hello.Cities["her"].Seq != 1 || len(hello.Cities["her"].Boards) != 1 {
		t.Fatalf("bad hello %#v", hello)
	}
	b2 := Board{Stop: "D", At: now.Unix() + 1, Rows: []LiveRow{row("10", "35.3", "25.12", 1, "v1")}}
	c.mu.Lock()
	c.applyBoardLocked(b2, true)
	c.mu.Unlock()
	var got streamMessage
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Type != "board" || got.Event == nil || got.Event.Seq != 2 || got.Event.Board.Stop != "D" {
		t.Fatalf("bad board event %#v", got)
	}
}

func TestReadStreamOffLockReplayMatchesSequentialAndPreservesShown(t *testing.T) {
	m := buildModel(lineRaw())
	clock := athensClock(time.Now().Unix())
	base := clock.Midnight + 36000 + 60 // 10:01 Athens time, matching lineRaw's 10:00 trip
	codedVeh := strings.ReplaceAll(clock.Date, "-", "") + "_10_0100000_10_00"
	nowFn := func() time.Time { return time.Unix(base, 0) }

	boards := []Board{
		{Stop: "C", At: base, Rows: []LiveRow{
			row("10", "35.3", "25.11", 2, codedVeh),
			row("10", "35.3", "25.105", 3, "dev-1"),
		}},
		{Stop: "D", At: base + 15, Rows: []LiveRow{
			row("10", "35.3", "25.12", 1, codedVeh),
			row("10", "35.3", "25.115", 2, "dev-1"),
		}},
		// Against-route sighting for dev-1 (moves backwards along the route)
		{Stop: "C", At: base + 30, Rows: []LiveRow{
			row("10", "35.3", "25.108", 2, "dev-1"),
		}},
	}

	seqCity := &City{
		Conf:   Conf{ID: "her"},
		model:  m,
		live:   newLiveCity(m),
		health: &LineHealth{Since: base - 100, LastLive: map[string]int64{}, FirstSeen: map[string]int64{}},
		runs:   &runLog{Runs: map[string]*runSeen{}},
		now:    nowFn,
	}
	seqCity.mu.Lock()
	for _, b := range boards {
		seqCity.applyReplayLocked(b)
	}
	seqCity.streamSeq = uint64(len(boards))
	seqCity.mu.Unlock()

	offCity := &City{
		Conf:   Conf{ID: "her"},
		model:  m,
		live:   newLiveCity(m),
		health: &LineHealth{Since: base - 100, LastLive: map[string]int64{}, FirstSeen: map[string]int64{}},
		runs:   &runLog{Runs: map[string]*runSeen{}},
		now:    nowFn,
	}
	wantShown := map[string]shownAt{
		codedVeh: {route: "10", m: 950, at: base - 5, seen: base - 10},
	}
	offCity.live.shown[codedVeh] = wantShown[codedVeh]

	snapEvents := make([]streamEvent, len(boards))
	for i, b := range boards {
		snapEvents[i] = streamEvent{City: "her", Seq: uint64(i + 1), Board: b}
	}
	hello := streamMessage{
		Type: "hello",
		Cities: map[string]streamSnapshot{
			"her": {Seq: uint64(len(boards)), Boards: snapEvents},
		},
	}

	serverConn, clientConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		_ = json.NewEncoder(serverConn).Encode(hello)
	}()

	followerSvc := &Service{cities: map[string]*City{"her": offCity}, order: []*City{offCity}}
	_ = followerSvc.readStream(clientConn)

	seqCity.mu.Lock()
	offCity.mu.Lock()
	defer seqCity.mu.Unlock()
	defer offCity.mu.Unlock()

	if !reflect.DeepEqual(seqCity.live.Buses, offCity.live.Buses) {
		t.Fatalf("live.Buses mismatch\nseq=%#v\noff=%#v", seqCity.live.Buses, offCity.live.Buses)
	}
	if !reflect.DeepEqual(seqCity.live.Boards, offCity.live.Boards) {
		t.Fatalf("live.Boards mismatch\nseq=%#v\noff=%#v", seqCity.live.Boards, offCity.live.Boards)
	}
	if !reflect.DeepEqual(seqCity.health.LastLive, offCity.health.LastLive) {
		t.Fatalf("health.LastLive mismatch\nseq=%#v\noff=%#v", seqCity.health.LastLive, offCity.health.LastLive)
	}
	if !reflect.DeepEqual(seqCity.runs.Runs, offCity.runs.Runs) {
		t.Fatalf("runs.Runs mismatch\nseq=%#v\noff=%#v", seqCity.runs.Runs, offCity.runs.Runs)
	}
	if len(offCity.runs.Runs) == 0 {
		t.Fatal("expected at least one run to be noted in runs.Runs")
	}
	if offCity.streamSeq != seqCity.streamSeq {
		t.Fatalf("streamSeq = %d, want %d", offCity.streamSeq, seqCity.streamSeq)
	}
	if offCity.boarded != seqCity.boarded || !offCity.boarded {
		t.Fatalf("boarded = %v, want true", offCity.boarded)
	}
	if !reflect.DeepEqual(offCity.live.shown, wantShown) {
		t.Fatalf("live.shown was not preserved\ngot=%#v\nwant=%#v", offCity.live.shown, wantShown)
	}
}

func testRichModel() *Model {
	var lines []RawLine
	var stops []RawStop
	sequences := map[string][]RawSeq{}
	points := map[string][]RawPoints{}
	trips := map[string][]RawTripRow{}

	const (
		numRoutes   = 10
		numVertices = 200
		numStops    = 30
	)
	for r := 0; r < numRoutes; r++ {
		lineCode := fmt.Sprintf("L%02d", r+1)
		routeCode := fmt.Sprintf("R%02d", r+1)
		latBase := 35.30 + float64(r)*0.005
		lines = append(lines, RawLine{
			Code:      lineCode,
			Name:      "Line " + lineCode,
			Color:     "#1565c0",
			TextColor: "#ffffff",
			Routes:    []RawRouteRef{{Code: routeCode, Name: "Route " + routeCode, Direction: 1}},
		})
		rpts := make([]RawPoint, numVertices)
		for v := 0; v < numVertices; v++ {
			rpts[v] = RawPoint{
				Sequence:  v + 1,
				Latitude:  Num(latBase),
				Longitude: Num(25.10 + float64(v)*0.0005),
			}
		}
		points[lineCode] = []RawPoints{{RouteCode: routeCode, RoutePoints: rpts}}

		seq := make([]RawSeq, numStops)
		for s := 0; s < numStops; s++ {
			stopCode := fmt.Sprintf("%s_S%02d", routeCode, s+1)
			vIdx := (s * (numVertices - 1)) / (numStops - 1)
			stops = append(stops, RawStop{
				Code:       stopCode,
				Name:       "Stop " + stopCode,
				Latitude:   Num(latBase),
				Longitude:  Num(25.10 + float64(vIdx)*0.0005),
				LineCodes:  []string{lineCode},
				RouteCodes: []string{routeCode},
			})
			seq[s] = RawSeq{Sequence: s + 1, Code: stopCode}
		}
		sequences[routeCode] = seq
		trips[routeCode] = []RawTripRow{}
	}
	return buildModel(&RawCity{
		Lines:     lines,
		Stops:     stops,
		Sequences: sequences,
		Points:    points,
		Trips:     trips,
	})
}

func testRichBoards(count int, baseUnix int64) []Board {
	boards := make([]Board, count)
	for i := 0; i < count; i++ {
		rIdx := i % 10
		routeCode := fmt.Sprintf("R%02d", rIdx+1)
		lineCode := fmt.Sprintf("L%02d", rIdx+1)
		latBase := 35.30 + float64(rIdx)*0.005
		stopCode := fmt.Sprintf("%s_S30", routeCode)
		rows := make([]LiveRow, 6)
		for j := 0; j < 6; j++ {
			vPos := (i + j*15) % 180
			rows[j] = LiveRow{
				LineCode:      lineCode,
				RouteCode:     routeCode,
				Latitude:      Num(latBase),
				Longitude:     Num(25.10 + float64(vPos)*0.0005),
				DepartureMins: Num(2 + j),
				VehicleCode:   fmt.Sprintf("dev-%d-%d", rIdx, j),
			}
		}
		boards[i] = Board{Stop: stopCode, At: baseUnix + int64(i%300), Rows: rows}
	}
	return boards
}

func TestStreamSnapshotAndReplayDoNotHoldCityLock(t *testing.T) {
	m := testRichModel()
	now := time.Unix(1_700_000_000, 0)
	nowFn := func() time.Time { return now }

	// Part 1: streamSnapshot must not acquire c.mu.Lock() across boardLog.snapshot().
	// Holding c.mu while calling streamSnapshot verifies lock-free snapshotting deterministically,
	// and concurrent staticLines probes verify race-free low-latency reads under c.mu.
	boards := testRichBoards(200, now.Unix())
	bl := newBoardLog(nowFn)
	bl.maxAge = 24 * time.Hour
	bl.maxBytes = 1 << 30
	for _, b := range boards {
		bl.append(b)
	}
	collectorCity := &City{
		Conf:      Conf{ID: "her"},
		model:     m,
		live:      newLiveCity(m),
		health:    &LineHealth{LastLive: map[string]int64{}, FirstSeen: map[string]int64{}},
		runs:      &runLog{Runs: map[string]*runSeen{}},
		now:       nowFn,
		boardsLog: bl,
		boarded:   true,
	}
	collectorSvc := &Service{cities: map[string]*City{"her": collectorCity}, order: []*City{collectorCity}}

	collectorCity.mu.Lock()
	snapDone := make(chan streamMessage, 1)
	go func() {
		snapDone <- collectorSvc.streamSnapshot()
	}()
	select {
	case snap := <-snapDone:
		if got := len(snap.Cities["her"].Boards); got != len(boards) {
			collectorCity.mu.Unlock()
			t.Fatalf("snapshot boards = %d, want %d", got, len(boards))
		}
	case <-time.After(2 * time.Second):
		collectorCity.mu.Unlock()
		t.Fatal("streamSnapshot blocked waiting on c.mu")
	}
	collectorCity.mu.Unlock()

	var stopSnapProbe atomic.Bool
	var snapProbes atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stopSnapProbe.Load() {
			_ = collectorCity.staticLines()
			snapProbes.Add(1)
			time.Sleep(time.Millisecond)
		}
	}()
	for i := 0; i < 5; i++ {
		_ = collectorSvc.streamSnapshot()
	}
	stopSnapProbe.Store(true)
	wg.Wait()
	if snapProbes.Load() == 0 {
		t.Fatal("expected concurrent staticLines probes during streamSnapshot")
	}

	// Part 2: single-city readStream replay must not hold c.mu across board replay.
	replayBoards := testRichBoards(600, now.Unix())
	replayEvents := make([]streamEvent, len(replayBoards))
	for i, b := range replayBoards {
		replayEvents[i] = streamEvent{City: "her", Seq: uint64(i + 1), Board: b}
	}
	hello := streamMessage{
		Type:   "hello",
		Cities: map[string]streamSnapshot{"her": {Seq: uint64(len(replayBoards)), Boards: replayEvents}},
	}

	followerCity := &City{
		Conf:    Conf{ID: "her"},
		model:   m,
		live:    newLiveCity(m),
		health:  &LineHealth{LastLive: map[string]int64{}, FirstSeen: map[string]int64{}},
		runs:    &runLog{Runs: map[string]*runSeen{}},
		now:     nowFn,
		boarded: true,
	}
	followerSvc := &Service{cities: map[string]*City{"her": followerCity}, order: []*City{followerCity}}

	serverConn, clientConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		_ = json.NewEncoder(serverConn).Encode(hello)
	}()

	var stopReplayProbe atomic.Bool
	var probesDuringReplay atomic.Int64
	var maxProbeNS atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stopReplayProbe.Load() {
			t0 := time.Now()
			_ = followerCity.staticLines()
			d := time.Since(t0).Nanoseconds()
			for {
				cur := maxProbeNS.Load()
				if d <= cur || maxProbeNS.CompareAndSwap(cur, d) {
					break
				}
			}
			followerCity.mu.Lock()
			seq := followerCity.streamSeq
			followerCity.mu.Unlock()
			if seq == 0 {
				probesDuringReplay.Add(1)
			}
			time.Sleep(time.Millisecond)
		}
	}()

	replayStart := time.Now()
	_ = followerSvc.readStream(clientConn)
	replayDur := time.Since(replayStart)
	stopReplayProbe.Store(true)
	wg.Wait()

	followerCity.mu.Lock()
	gotSeq := followerCity.streamSeq
	followerCity.mu.Unlock()
	if gotSeq != uint64(len(replayBoards)) {
		t.Fatalf("follower streamSeq = %d, want %d", gotSeq, len(replayBoards))
	}
	if probesDuringReplay.Load() < 5 {
		t.Fatalf("expected staticLines probes to succeed while replay was in flight (got %d during %v replay)",
			probesDuringReplay.Load(), replayDur)
	}
	maxProbe := time.Duration(maxProbeNS.Load())
	if maxProbe >= replayDur/2 {
		t.Fatalf("staticLines stalled during replay: maxProbe=%v replayDur=%v", maxProbe, replayDur)
	}
}

func TestReadStream28CityReplayWithConcurrentLivePublishOver1024(t *testing.T) {
	m := testRichModel()
	now := time.Unix(1_700_000_000, 0)
	nowFn := func() time.Time { return now }

	const (
		numCities      = 28
		initialPerCity = 60 // 1,680 boards in hello snapshot
		livePerCity    = 50 // 1,400 live events (> 1,024 collector c.q capacity)
	)
	initialBoards := testRichBoards(initialPerCity, now.Unix())
	collectorSvc := &Service{cities: map[string]*City{}}
	followerSvc := &Service{cities: map[string]*City{}}
	for i := 0; i < numCities; i++ {
		id := fmt.Sprintf("c%02d", i)
		bl := newBoardLog(nowFn)
		bl.maxAge = 24 * time.Hour
		bl.maxBytes = 1 << 30
		for _, b := range initialBoards {
			bl.append(b)
		}
		cc := &City{Conf: Conf{ID: id}, model: m, live: newLiveCity(m), now: nowFn, boardsLog: bl}
		collectorSvc.cities[id] = cc
		collectorSvc.order = append(collectorSvc.order, cc)

		fc := &City{
			Conf:   Conf{ID: id},
			model:  m,
			live:   newLiveCity(m),
			health: &LineHealth{LastLive: map[string]int64{}, FirstSeen: map[string]int64{}},
			runs:   &runLog{Runs: map[string]*runSeen{}},
			now:    nowFn,
		}
		followerSvc.cities[id] = fc
		followerSvc.order = append(followerSvc.order, fc)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	socket := filepath.Join(t.TempDir(), "collector28.sock")
	h := newBoardStream(collectorSvc.streamSnapshot)
	go func() { _ = h.serve(ctx, socket) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		h.mu.Lock()
		n := len(h.clients)
		h.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	readErrCh := make(chan error, 1)
	go func() {
		readErrCh <- followerSvc.readStream(conn)
	}()

	liveBoard := initialBoards[0]
	liveBoard.At = now.Unix() + 500
	for step := 1; step <= livePerCity; step++ {
		for _, cc := range collectorSvc.order {
			seq := cc.boardsLog.append(liveBoard)
			h.publish(streamEvent{City: cc.Conf.ID, Seq: seq, Board: liveBoard})
			time.Sleep(time.Millisecond)
		}
	}

	wantSeq := uint64(initialPerCity + livePerCity)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-readErrCh:
			t.Fatalf("readStream exited unexpectedly before applying all live events: %v", err)
		default:
		}
		allDone := true
		for _, fc := range followerSvc.order {
			fc.mu.Lock()
			seq := fc.streamSeq
			fc.mu.Unlock()
			if seq < wantSeq {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, fc := range followerSvc.order {
		fc.mu.Lock()
		seq := fc.streamSeq
		boarded := fc.boarded
		fc.mu.Unlock()
		if seq != wantSeq || !boarded {
			t.Fatalf("city %s: streamSeq=%d (want %d) boarded=%v", fc.Conf.ID, seq, wantSeq, boarded)
		}
	}

	h.mu.Lock()
	remainingClients := len(h.clients)
	h.mu.Unlock()
	if remainingClients != 1 {
		t.Fatalf("remaining_clients = %d, want 1", remainingClients)
	}

	_ = conn.Close()
	select {
	case <-readErrCh:
	case <-time.After(2 * time.Second):
		t.Fatal("readStream did not exit after connection close")
	}
}

func TestBoardStreamAcceptLoopDoesNotBlockOnSnapshot(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var calls atomic.Int32

	h := newBoardStream(func() streamMessage {
		n := calls.Add(1)
		if n == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		return streamMessage{Type: "hello", Cities: map[string]streamSnapshot{"her": {Seq: 1}}}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	socket := filepath.Join(t.TempDir(), "accept.sock")
	go func() { _ = h.serve(ctx, socket) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	c1, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	<-firstStarted

	// Second client must be accepted and receive its hello even while first client's snapshot is blocked.
	c2, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	var hello streamMessage
	if err := json.NewDecoder(bufio.NewReader(c2)).Decode(&hello); err != nil {
		close(releaseFirst)
		t.Fatalf("second client blocked behind first client's snapshot: %v", err)
	}
	close(releaseFirst)
}

func TestReadStreamClosesReaderCleanlyOnCursorGap(t *testing.T) {
	m := buildModel(lineRaw())
	now := time.Unix(50_000, 0)
	c := &City{Conf: Conf{ID: "her"}, model: m, live: newLiveCity(m), now: func() time.Time { return now }}
	s := &Service{cities: map[string]*City{"her": c}, order: []*City{c}}

	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()

	go func() {
		enc := json.NewEncoder(serverConn)
		_ = enc.Encode(streamMessage{
			Type:   "hello",
			Cities: map[string]streamSnapshot{"her": {Seq: 1}},
		})
		// Send seq 5 after seq 1 (cursor gap), then keep serverConn open so reader would block on Decode if not closed.
		_ = enc.Encode(streamMessage{
			Type:  "board",
			Event: &streamEvent{City: "her", Seq: 5, Board: Board{Stop: "C", At: now.Unix()}},
		})
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- s.readStream(clientConn)
	}()

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "cursor gap") {
			t.Fatalf("expected cursor gap error, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readStream hung waiting for socket reader goroutine to exit on cursor gap")
	}
}

func TestReadStreamNilModelAdvancesCursorWithoutGap(t *testing.T) {
	now := time.Unix(50_000, 0)
	c := &City{Conf: Conf{ID: "her"}, now: func() time.Time { return now }}
	s := &Service{cities: map[string]*City{"her": c}, order: []*City{c}}

	serverConn, clientConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		enc := json.NewEncoder(serverConn)
		_ = enc.Encode(streamMessage{
			Type: "hello",
			Cities: map[string]streamSnapshot{
				"her": {
					Seq: 3,
					Boards: []streamEvent{
						{City: "her", Seq: 3, Board: Board{Stop: "C", At: now.Unix()}},
					},
				},
			},
		})
		_ = enc.Encode(streamMessage{
			Type:  "board",
			Event: &streamEvent{City: "her", Seq: 4, Board: Board{Stop: "D", At: now.Unix() + 1}},
		})
	}()

	err := s.readStream(clientConn)
	if err != nil && strings.Contains(err.Error(), "cursor gap") {
		t.Fatalf("nil model triggered cursor gap: %v", err)
	}
	c.mu.Lock()
	gotSeq := c.streamSeq
	gotCollectorAt := c.collectorAt
	c.mu.Unlock()
	if gotSeq != 4 {
		t.Fatalf("streamSeq = %d, want 4", gotSeq)
	}
	if gotCollectorAt == 0 {
		t.Fatal("expected collectorAt to be updated")
	}
}

func TestReadStreamModelSwapDuringReplayAdvancesCursorWithoutGap(t *testing.T) {
	m1 := testRichModel()
	m2 := testRichModel()
	now := time.Unix(1_700_000_000, 0)
	nowFn := func() time.Time { return now }

	replayBoards := testRichBoards(300, now.Unix())
	replayEvents := make([]streamEvent, len(replayBoards))
	for i, b := range replayBoards {
		replayEvents[i] = streamEvent{City: "her", Seq: uint64(i + 1), Board: b}
	}
	nextSeq := uint64(len(replayBoards) + 1)

	c := &City{
		Conf:   Conf{ID: "her"},
		model:  m1,
		live:   newLiveCity(m1),
		health: &LineHealth{LastLive: map[string]int64{}, FirstSeen: map[string]int64{}},
		runs:   &runLog{Runs: map[string]*runSeen{}},
		now:    nowFn,
	}
	s := &Service{cities: map[string]*City{"her": c}, order: []*City{c}}

	serverConn, clientConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		enc := json.NewEncoder(serverConn)
		_ = enc.Encode(streamMessage{
			Type:   "hello",
			Cities: map[string]streamSnapshot{"her": {Seq: uint64(len(replayBoards)), Boards: replayEvents}},
		})
		_ = enc.Encode(streamMessage{
			Type:  "board",
			Event: &streamEvent{City: "her", Seq: nextSeq, Board: replayBoards[0]},
		})
	}()

	// Swap model concurrently while replaySnapshot is in flight.
	go func() {
		time.Sleep(time.Millisecond)
		c.mu.Lock()
		c.model = m2
		c.live = newLiveCity(m2)
		c.mu.Unlock()
	}()

	err := s.readStream(clientConn)
	if err != nil && strings.Contains(err.Error(), "cursor gap") {
		t.Fatalf("model swap during replay triggered cursor gap: %v", err)
	}
	c.mu.Lock()
	gotSeq := c.streamSeq
	gotModel := c.model
	gotLiveModel := c.live.model
	c.mu.Unlock()
	if gotSeq != nextSeq {
		t.Fatalf("streamSeq = %d, want %d", gotSeq, nextSeq)
	}
	if gotLiveModel != gotModel {
		t.Fatalf("c.live.model does not match current c.model")
	}
}
