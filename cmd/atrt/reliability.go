package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/reliability"
)

// line-reliability writes the central line reliability file (stats branch v1/reliability.json).
func lineReliabilityCmd(args []string) error {
	fs := flag.NewFlagSet("line-reliability", flag.ExitOnError)
	days := fs.String("days", "", "directory of day files (YYYY-MM-DD.json)")
	out := fs.String("out", "", "output JSON file")
	fs.Parse(args)
	if *days == "" || *out == "" {
		return fmt.Errorf("line-reliability: -days and -out are required")
	}
	ds, err := reliability.LoadDays(*days)
	if err != nil {
		return fmt.Errorf("line-reliability: %w", err)
	}
	if len(ds) == 0 {
		return fmt.Errorf("line-reliability: no day files in %s", *days)
	}
	b, err := json.Marshal(reliability.Compute(ds, time.Now()))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(*out), filepath.Base(*out)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), *out)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
