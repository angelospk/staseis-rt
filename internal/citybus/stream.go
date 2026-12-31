package citybus

// The live stream is deliberately a small, local-only protocol. It keeps polling in one
// process while API processes rebuild their derived state from raw boards. NDJSON makes the
// stream inspectable and lets a reader reconnect without shared memory.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type streamEvent struct {
	City  string `json:"city"`
	Seq   uint64 `json:"seq"`
	Board Board  `json:"board"`
}

type streamSnapshot struct {
	Seq    uint64        `json:"seq"`
	Boards []streamEvent `json:"boards"`
}

type streamMessage struct {
	Type   string                    `json:"type"`
	Boot   string                    `json:"boot,omitempty"`
	Cities map[string]streamSnapshot `json:"cities,omitempty"`
	Event  *streamEvent              `json:"event,omitempty"`
}

type boardStreamClient struct {
	conn net.Conn
	q    chan streamMessage
	done chan struct{}
	once sync.Once
}

func (c *boardStreamClient) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// boardStream broadcasts boards without ever making an upstream poll wait for a slow API reader.
type boardStream struct {
	mu       sync.Mutex
	clients  map[*boardStreamClient]struct{}
	snapshot func() streamMessage
	boot     string
}

func newBoardStream(snapshot func() streamMessage) *boardStream {
	return &boardStream{clients: map[*boardStreamClient]struct{}{}, snapshot: snapshot,
		boot: fmt.Sprintf("%d", time.Now().UnixNano())}
}

func (h *boardStream) publish(e streamEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := streamMessage{Type: "board", Event: &e}
	for c := range h.clients {
		select {
		case c.q <- m:
		default:
			// A reader that cannot keep up must reconnect and take a fresh snapshot. Never block
			// the collector or let an old reader silently miss a board.
			c.close()
			delete(h.clients, c)
		}
	}
}

func (h *boardStream) remove(c *boardStreamClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
	c.close()
}

func (h *boardStream) serve(ctx context.Context, socket string) error {
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		return err
	}
	if st, err := os.Stat(socket); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("collector socket exists and is not a socket: %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return fmt.Errorf("remove stale collector socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(socket)
		h.mu.Lock()
		clients := make([]*boardStreamClient, 0, len(h.clients))
		for c := range h.clients {
			clients = append(clients, c)
		}
		h.mu.Unlock()
		for _, c := range clients {
			h.remove(c)
		}
	}()
	if err := os.Chmod(socket, 0o660); err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		c := &boardStreamClient{conn: conn, q: make(chan streamMessage, 1024), done: make(chan struct{})}
		h.mu.Lock()
		h.clients[c] = struct{}{}
		h.mu.Unlock()
		// Snapshot outside h.mu. Polling holds c.mu while it publishes, so taking h.mu and
		// then c.mu here would deadlock. Events queued during the snapshot are harmless because
		// the follower ignores sequences at or below the hello cursor.
		hello := h.snapshot()
		hello.Boot = h.boot
		go h.writeClient(c, hello)
	}
}

func (h *boardStream) writeClient(c *boardStreamClient, hello streamMessage) {
	defer h.remove(c)
	enc := json.NewEncoder(c.conn)
	if err := enc.Encode(hello); err != nil {
		return
	}
	for {
		select {
		case m := <-c.q:
			if err := enc.Encode(m); err != nil {
				return
			}
		case <-c.done:
			return
		}
	}
}

func (s *Service) streamSnapshot() streamMessage {
	m := streamMessage{Type: "hello", Cities: map[string]streamSnapshot{}}
	for _, c := range s.order {
		c.mu.Lock()
		var next uint64
		var boards []boardEvent
		if c.boardsLog != nil {
			next, boards = c.boardsLog.snapshot()
		}
		items := make([]streamEvent, 0, len(boards))
		for _, e := range boards {
			items = append(items, streamEvent{City: c.Conf.ID, Seq: e.Seq, Board: e.Board})
		}
		c.mu.Unlock()
		m.Cities[c.Conf.ID] = streamSnapshot{Seq: next, Boards: items}
	}
	return m
}

func (s *Service) followStream(ctx context.Context, socket string) {
	for ctx.Err() == nil {
		d := net.Dialer{Timeout: 5 * time.Second}
		conn, err := d.DialContext(ctx, "unix", socket)
		if err != nil {
			sleepCtx(ctx, time.Second)
			continue
		}
		err = s.readStream(ctx, conn)
		_ = conn.Close()
		if err != nil && ctx.Err() == nil {
			s.log.Warn("collector stream disconnected", "err", err)
		}
		sleepCtx(ctx, time.Second)
	}
}

func (s *Service) readStream(ctx context.Context, conn net.Conn) error {
	dec := json.NewDecoder(bufio.NewReader(conn))
	var hello streamMessage
	if err := dec.Decode(&hello); err != nil {
		return err
	}
	if hello.Type != "hello" || len(hello.Cities) == 0 {
		return errors.New("collector stream has no hello snapshot")
	}
	for id, snap := range hello.Cities {
		c := s.cities[id]
		if c == nil {
			continue
		}
		c.mu.Lock()
		for _, e := range snap.Boards {
			c.applyReplayLocked(e.Board)
		}
		c.streamSeq = snap.Seq
		c.collectorAt = time.Now().Unix()
		c.mu.Unlock()
	}
	for {
		var m streamMessage
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				return err
			}
			return err
		}
		if m.Type != "board" || m.Event == nil {
			continue
		}
		c := s.cities[m.Event.City]
		if c == nil {
			continue
		}
		c.mu.Lock()
		if m.Event.Seq <= c.streamSeq {
			c.mu.Unlock()
			continue
		}
		if m.Event.Seq != c.streamSeq+1 {
			c.mu.Unlock()
			return fmt.Errorf("collector cursor gap for %s: got %d after %d", m.Event.City, m.Event.Seq, c.streamSeq)
		}
		c.applyReplayLocked(m.Event.Board)
		c.streamSeq = m.Event.Seq
		c.collectorAt = time.Now().Unix()
		c.mu.Unlock()
	}
}
