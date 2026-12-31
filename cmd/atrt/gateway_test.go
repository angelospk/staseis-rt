package main

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestGatewayStateSwitchesOnlyKnownSlots(t *testing.T) {
	blue, _ := url.Parse("http://127.0.0.1:8104")
	green, _ := url.Parse("http://127.0.0.1:8105")
	s := &gatewayState{active: map[string]*url.URL{"blue": blue, "green": green}}
	file := filepath.Join(t.TempDir(), "active")
	if err := os.WriteFile(file, []byte("blue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.reload(file); err != nil || s.target().Host != "127.0.0.1:8104" {
		t.Fatalf("blue reload: %v target=%v", err, s.target())
	}
	if err := os.WriteFile(file+".tmp", []byte("green\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file+".tmp", file); err != nil {
		t.Fatal(err)
	}
	if err := s.reload(file); err != nil || s.target().Host != "127.0.0.1:8105" {
		t.Fatalf("green reload: %v target=%v", err, s.target())
	}
	if err := os.WriteFile(file, []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.reload(file); err == nil {
		t.Fatal("unknown slot accepted")
	}
}
