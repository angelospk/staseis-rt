package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// gateway serves the public citybus endpoint and switches between two local API slots by an
// atomic one-word file update. It has no application state and can be restarted independently.
func gateway(args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8103", "HTTP listen address")
	blue := fs.String("blue", "http://127.0.0.1:8104", "blue API slot")
	green := fs.String("green", "http://127.0.0.1:8105", "green API slot")
	active := fs.String("active-file", "/var/lib/atrt/active-slot", "file containing blue or green")
	if err := fs.Parse(args); err != nil {
		return err
	}
	backends := map[string]*url.URL{}
	for name, raw := range map[string]string{"blue": *blue, "green": *green} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" || u.Host == "" {
			return fmt.Errorf("bad %s backend %q", name, raw)
		}
		backends[name] = u
	}
	state := &gatewayState{active: backends}
	if err := state.reload(*active); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go state.watch(ctx, *active)
	proxy := httputil.NewSingleHostReverseProxy(backends["blue"])
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "gateway upstream unavailable", http.StatusBadGateway)
	}
	proxy.Director = func(r *http.Request) {
		target := state.target()
		r.URL.Scheme = target.Scheme
		r.URL.Host = target.Host
		r.Host = target.Host
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	srv := &http.Server{Addr: *listen, Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	log.Info("gateway serving", "listen", *listen, "active-file", *active)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type gatewayState struct {
	active map[string]*url.URL
	value  atomic.Value // *url.URL
}

func (s *gatewayState) target() *url.URL { return s.value.Load().(*url.URL) }

func (s *gatewayState) reload(file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read active slot: %w", err)
	}
	name := strings.TrimSpace(string(b))
	u := s.active[name]
	if u == nil {
		return fmt.Errorf("active slot must be blue or green, got %q", name)
	}
	s.value.Store(u)
	return nil
}

func (s *gatewayState) watch(ctx context.Context, file string) {
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	var last string
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			name := strings.TrimSpace(string(b))
			if name == last {
				continue
			}
			if s.active[name] != nil && s.reload(file) == nil {
				last = name
			}
		}
	}
}
