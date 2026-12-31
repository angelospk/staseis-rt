package citybus

import (
	"sync"
	"time"
)

const (
	boardLogAge = 10 * time.Minute
	boardLogCap = 10 << 20
)

// boardEvent is the replay seam between the collector and an API reader. The sequence is
// per city and increases in the same critical section that applies the board to liveCity.
type boardEvent struct {
	Seq   uint64
	Board Board
	bytes int
}

// boardLog retains recent raw board answers. Raw boards are intentional. Replaying derived
// sightings would couple the collector to the API's model version and lose history needed for
// device-bus matching and against-route detection.
type boardLog struct {
	mu       sync.Mutex
	events   []boardEvent
	next     uint64
	bytes    int
	maxAge   time.Duration
	maxBytes int
	now      func() time.Time
}

func newBoardLog(now func() time.Time) *boardLog {
	return &boardLog{maxAge: boardLogAge, maxBytes: boardLogCap, now: now}
}

func (l *boardLog) append(b Board) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next++
	e := boardEvent{Seq: l.next, Board: cloneBoard(b), bytes: boardBytes(b)}
	l.events = append(l.events, e)
	l.bytes += e.bytes
	l.pruneLocked()
	return e.Seq
}

// after returns events after seq in order. false means the cursor fell behind the retained log
// and the reader must reset from current state instead of silently missing a bus movement.
func (l *boardLog) after(seq uint64) ([]boardEvent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) == 0 {
		return nil, seq == l.next
	}
	if seq > l.next {
		return nil, false
	}
	first := l.events[0].Seq
	if seq < first-1 {
		return nil, false
	}
	start := int(seq + 1 - first)
	if start >= len(l.events) {
		return nil, true
	}
	out := make([]boardEvent, len(l.events)-start)
	copy(out, l.events[start:])
	for i := range out {
		out[i].Board = cloneBoard(out[i].Board)
	}
	return out, true
}

func (l *boardLog) retained() (events, bytes int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events), l.bytes
}

// snapshot returns all retained boards and the current cursor. A new API reader must replay every
// retained event in order because against-route and device-bus matching depend on prior sightings.
// The snapshot is bounded by the same log limits as replay.
func (l *boardLog) snapshot() (next uint64, events []boardEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	next = l.next
	events = make([]boardEvent, len(l.events))
	for i, e := range l.events {
		e.Board = cloneBoard(e.Board)
		events[i] = e
	}
	return next, events
}

func (l *boardLog) pruneLocked() {
	cutoff := l.now().Unix() - int64(l.maxAge/time.Second)
	for len(l.events) > 0 && (l.events[0].Board.At < cutoff || l.bytes > l.maxBytes) {
		l.bytes -= l.events[0].bytes
		l.events[0] = boardEvent{}
		l.events = l.events[1:]
	}
	if len(l.events) == 0 {
		l.events = nil
	} else if cap(l.events) > 4*len(l.events) {
		kept := make([]boardEvent, len(l.events))
		copy(kept, l.events)
		l.events = kept
	}
}

func boardBytes(b Board) int {
	// This is a conservative heuristic for the JSON event size. It avoids a marshal allocation on
	// every hot-path board while keeping the cap bounded. The cap is an operational guard, not a
	// wire-format limit.
	return 64 + len(b.Stop) + len(b.Rows)*256
}

func cloneBoard(b Board) Board {
	b.Rows = append([]LiveRow(nil), b.Rows...)
	return b
}
