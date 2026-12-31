package citybus

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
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
