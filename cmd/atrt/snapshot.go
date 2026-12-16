package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
	"github.com/angelospk/athens-transit-rt/internal/release"
	"github.com/angelospk/athens-transit-rt/internal/staticsite"
	"github.com/angelospk/athens-transit-rt/internal/telematics"
	"github.com/angelospk/athens-transit-rt/internal/upstreamgtfs"
)

// Only watch verified whole-stop suspensions. OASA's short RSS feed can drop an
// open-ended notice long before service resumes. Remove the entry after reopening.
type stopSuspension struct {
	stopID string
	from   time.Time
}

// snapshot builds the release assets (snapshot + manifest) and the static map data.
func snapshot(args []string) error {
	oasa := telematics.New("", nil)
	oasa.MinGap = time.Second
	return buildSnapshot(args, oasa, time.Now(), []stopSuspension{
		// ΚΟΥΝΤΟΥΡΙΩΤΟΥ, until safe again: https://www.oasa.gr/?p=15190
		{"400507", time.Date(2026, 12, 1, 12, 18, 7, 0, gtfs.Athens)},
	})
}

func buildSnapshot(args []string, oasa *telematics.Client, now time.Time, notices []stopSuspension) error {
	fs := flag.NewFlagSet("snapshot", flag.ExitOnError)
	gtfsZip := fs.String("gtfs", "", "GTFS zip to use (default: download from data.gov.gr into --work)")
	work := fs.String("work", "work", "scratch directory for the download")
	out := fs.String("out", "dist", "directory for snapshot.bin and manifest.json")
	site := fs.String("site", "site", "directory for the static map data (static/v1/...)")
	ifChanged := fs.Bool("if-changed", false, "skip an unchanged GTFS and stop suspension list")
	manifestURL := fs.String("manifest-url", release.DefaultBaseURL+release.ManifestName, "current manifest for source changes and stop suspensions")
	names := fs.Bool("names", true, "fetch English line names from OASA telematics (1 request)")
	ckan := fs.String("ckan", upstreamgtfs.Package, "CKAN package_show of the OSY dataset")
	fs.Parse(args)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Minute}
	setOutput := func(changed bool, expires string) {
		if p := os.Getenv("GITHUB_OUTPUT"); p != "" {
			f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
			if err == nil {
				fmt.Fprintf(f, "changed=%v\nexpires=%s\n", changed, expires)
				f.Close()
			}
		}
	}

	var v upstreamgtfs.Version
	var suspensions map[string]bool
	path := *gtfsZip
	if path == "" {
		// No fallback URL: when CKAN fails the run fails and the published release stays.
		url, err := upstreamgtfs.FetchResourceURL(ctx, client, *ckan, upstreamgtfs.Resource)
		if err != nil {
			return err
		}
		fmt.Println("GTFS url:", url)
		if v, err = upstreamgtfs.Head(ctx, client, url); err != nil {
			return err
		}
		cur, err := currentManifest(ctx, client, *manifestURL)
		if err != nil {
			fmt.Fprintln(os.Stderr, "no usable current manifest, building:", err)
		}
		suspensions, err = stopSuspensions(ctx, oasa, now, notices, cur)
		if err != nil {
			return err
		}
		if *ifChanged && cur != nil && maps.Equal(cur.StopSuspensions, suspensions) && v.Same(upstreamgtfs.Version{
			ETag: cur.ETag, LastModified: cur.LastModified, Size: cur.GTFSSize,
		}) {
			fmt.Println("GTFS unchanged:", v.ETag, v.LastModified)
			setOutput(false, cur.GTFSExpires)
			return nil
		}
		if err := os.MkdirAll(*work, 0o755); err != nil {
			return err
		}
		path = filepath.Join(*work, "osy_gtfs.zip")
		if v, err = upstreamgtfs.Download(ctx, client, url, path); err != nil {
			return err
		}
	}
	start := time.Now()
	f, err := gtfs.LoadZip(path, gtfs.LoadOptions{Meta: gtfs.Meta{ETag: v.ETag, LastModified: v.LastModified,
		Size: v.Size, BuiltAt: now.Unix(), StopSuspensions: suspensions}})
	if err != nil {
		return err
	}
	m, err := release.Build(f, *out)
	if err != nil {
		return err
	}
	var tel []telematics.Line
	if *names {
		if tel, err = oasa.Lines(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "English line names unavailable:", err)
		}
	}
	if err := staticsite.Write(f, tel, *site); err != nil {
		return err
	}
	fmt.Printf("built GTFS %s (expires %s): %d trips, %d lines, snapshot %d bytes, in %s\n",
		m.GTFSVersion, m.GTFSExpires, len(f.Trips), len(f.Lines()), m.Size, time.Since(start).Round(time.Millisecond))
	setOutput(true, m.GTFSExpires)
	return nil
}

func stopSuspensions(ctx context.Context, oasa *telematics.Client, now time.Time, notices []stopSuspension, cur *release.Manifest) (map[string]bool, error) {
	suspensions := map[string]bool{}
	for _, notice := range notices {
		if now.Before(notice.from) {
			continue
		}
		served, err := oasa.StopServed(ctx, notice.stopID)
		if err != nil {
			// A runner outside Greece may not reach OASA. Keep the last decision
			// (including a reopening), falling back to the verified notice only
			// when this is its first publication.
			if cur == nil {
				return nil, err
			}
			closed, known := cur.StopSuspensions[notice.stopID]
			suspensions[notice.stopID] = !known || cur.BuiltAt < notice.from.Unix() || closed
			fmt.Fprintf(os.Stderr, "stop %s: keeping suspended=%t: %v\n", notice.stopID, suspensions[notice.stopID], err)
			continue
		}
		suspensions[notice.stopID] = !served
	}
	return suspensions, nil
}

func currentManifest(ctx context.Context, client *http.Client, url string) (*release.Manifest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var m release.Manifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}
