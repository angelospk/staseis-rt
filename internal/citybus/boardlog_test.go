package citybus

import (
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestBoardReplayMatchesLiveState(t *testing.T) {
	m := buildModel(lineRaw())
	clock := time.Unix(40_000, 0)
	newTestCity := func() *City {
		return &City{model: m, live: newLiveCity(m), now: func() time.Time { return clock }, boardsLog: newBoardLog(func() time.Time { return clock })}
	}
	collector, follower := newTestCity(), newTestCity()
	boards := []Board{
		{Stop: "C", At: clock.Unix(), Rows: []LiveRow{row("10", "35.3", "25.11", 2, "device-1")}},
		{Stop: "D", At: clock.Unix() + 10, Rows: []LiveRow{row("10", "35.3", "25.12", 1, "device-1")}},
		{Stop: "B", At: clock.Unix() + 20, Rows: []LiveRow{row("10", "35.3", "25.11", 2, "device-1")}},
	}
	seq := uint64(0)
	for _, b := range boards {
		collector.mu.Lock()
		collector.applyBoardLocked(b, true)
		collector.mu.Unlock()
		events, ok := collector.boardsLog.after(seq)
		if !ok || len(events) != 1 {
			t.Fatal("collector did not retain board")
		}
		follower.replayBoard(events[0])
		seq = events[0].Seq
	}
	collector.mu.Lock()
	follower.mu.Lock()
	defer collector.mu.Unlock()
	defer follower.mu.Unlock()
	if !reflect.DeepEqual(collector.live.Buses, follower.live.Buses) {
		t.Fatalf("replayed buses differ\ncollector=%#v\nfollower=%#v", collector.live.Buses, follower.live.Buses)
	}
	if !reflect.DeepEqual(collector.live.Boards, follower.live.Boards) {
		t.Fatalf("replayed boards differ\ncollector=%#v\nfollower=%#v", collector.live.Boards, follower.live.Boards)
	}
	if events, bytes := follower.boardsLog.retained(); events != 0 || bytes != 0 {
		t.Fatalf("replay recorded side effects in follower log: events=%d bytes=%d", events, bytes)
	}
}

func TestBoardLogReplaysInOrderAndCopiesRows(t *testing.T) {
	clock := time.Unix(1_000, 0)
	l := newBoardLog(func() time.Time { return clock })
	b := Board{Stop: "s", At: clock.Unix(), Rows: []LiveRow{{VehicleCode: "v1"}}}
	if got := l.append(b); got != 1 {
		t.Fatalf("first sequence = %d, want 1", got)
	}
	b.Rows[0].VehicleCode = "changed-after-append"
	events, ok := l.after(0)
	if !ok || len(events) != 1 || events[0].Seq != 1 {
		t.Fatalf("after(0) = %#v, %v", events, ok)
	}
	if got := events[0].Board.Rows[0].VehicleCode; got != "v1" {
		t.Fatalf("stored row changed through caller: %q", got)
	}
	events[0].Board.Rows[0].VehicleCode = "changed-after-read"
	events, _ = l.after(0)
	if got := events[0].Board.Rows[0].VehicleCode; got != "v1" {
		t.Fatalf("stored row changed through reader: %q", got)
	}
	if _, ok := l.after(99); ok {
		t.Fatal("future cursor reported as usable")
	}
}

func TestBoardLogExpiresOldCursor(t *testing.T) {
	clock := time.Unix(10_000, 0)
	l := newBoardLog(func() time.Time { return clock })
	l.append(Board{Stop: "old", At: clock.Unix() - int64(boardLogAge/time.Second) - 1})
	l.append(Board{Stop: "new", At: clock.Unix()})
	if _, ok := l.after(0); ok {
		t.Fatal("expired cursor reported as usable")
	}
	events, ok := l.after(1)
	if !ok || len(events) != 1 || events[0].Board.Stop != "new" {
		t.Fatalf("after(1) = %#v, %v", events, ok)
	}
}

func TestBoardLogByteCap(t *testing.T) {
	clock := time.Unix(20_000, 0)
	l := newBoardLog(func() time.Time { return clock })
	l.maxAge = 24 * time.Hour
	second := Board{Stop: "second", At: clock.Unix(), Rows: []LiveRow{{VehicleCode: "v"}}}
	l.maxBytes = boardBytes(second) + 1
	l.append(Board{Stop: "first", At: clock.Unix(), Rows: []LiveRow{{VehicleCode: "v"}}})
	l.append(second)
	events, ok := l.after(1)
	if !ok || len(events) != 1 || events[0].Board.Stop != "second" {
		t.Fatalf("byte cap did not retain only newest board: %#v, %v", events, ok)
	}
	if _, ok := l.after(0); ok {
		t.Fatal("byte-capped cursor reported as usable")
	}
}

func TestBoardLogConcurrentAppendAndRead(t *testing.T) {
	clock := time.Unix(30_000, 0)
	l := newBoardLog(func() time.Time { return clock })
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				l.append(Board{Stop: "s", At: clock.Unix(), Rows: []LiveRow{{VehicleCode: string(rune('a' + i))}}})
				if events, ok := l.after(0); !ok || len(events) == 0 {
					t.Errorf("concurrent read returned no events")
				}
			}
		}(i)
	}
	wg.Wait()
	events, ok := l.after(0)
	if !ok || len(events) == 0 {
		t.Fatalf("concurrent log has no usable events: %v", ok)
	}
	if len(events) != 400 {
		t.Fatalf("concurrent log retained %d events, want 400", len(events))
	}
	for i := 1; i < len(events); i++ {
		if events[i].Seq <= events[i-1].Seq {
			t.Fatalf("sequences out of order at %d", i)
		}
	}
}
