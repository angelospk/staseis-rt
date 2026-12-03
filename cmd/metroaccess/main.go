// Command metroaccess builds the metro station access data of the planner: per station its
// street entrances, the typical time from each entrance to the platform and back, and the time
// to change line at an interchange. See docs/research/2026-12-04-metro-access.md.
//
// The entrances come from the exodoi.staseis.gr project (OpenStreetMap, ODbL). They change when
// people fix the map, so the data is generated, never copied by hand:
//
//	go run ./cmd/metroaccess                      # fetch the entrances from GitHub
//	go run ./cmd/metroaccess -stations ~/metro-exits/seed/stations.json
//
// It reads data/metro/depths.json (sourced platform depths) and writes data/metro/access.json
// and the GTFS pathways overlay data/metro/gtfs-pathways/. Run it from the repository root.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const defaultStations = "https://raw.githubusercontent.com/angelospk/metro-exits/main/seed/stations.json"

func main() {
	stations := flag.String("stations", defaultStations, "stations.json: a file path or an http(s) URL")
	depths := flag.String("depths", "data/metro/depths.json", "sourced platform depths")
	out := flag.String("out", "data/metro/access.json", "access data to write")
	gtfs := flag.String("gtfs", "data/metro/gtfs-pathways", "GTFS pathways directory to write; empty skips it")
	flag.Parse()
	if err := run(*stations, *depths, *out, *gtfs); err != nil {
		fmt.Fprintln(os.Stderr, "metroaccess:", err)
		os.Exit(1)
	}
}

func run(stationsSrc, depthsPath, outPath, gtfsDir string) error {
	raw, err := readSource(stationsSrc)
	if err != nil {
		return err
	}
	var in StationsFile
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("stations.json: %w", err)
	}
	db, err := os.ReadFile(depthsPath)
	if err != nil {
		return err
	}
	var d DepthsFile
	if err := json.Unmarshal(db, &d); err != nil {
		return fmt.Errorf("%s: %w", depthsPath, err)
	}
	sum := sha256.Sum256(raw)
	a, err := generate(&in, &d, hex.EncodeToString(sum[:]))
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(outPath, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if gtfsDir != "" {
		if err := writeGTFS(a, gtfsDir); err != nil {
			return err
		}
	}
	entrances := 0
	for _, s := range a.Stations {
		entrances += len(s.Entrances)
	}
	fmt.Printf("%d stations, %d entrances, %d transfers -> %s\n", len(a.Stations), entrances, len(a.Transfers), outPath)
	return nil
}

func readSource(src string) ([]byte, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return os.ReadFile(src)
	}
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(src)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", src, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}
