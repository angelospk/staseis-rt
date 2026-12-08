package upstreamgtfs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A trimmed data.gov.gr package_show answer of the OSY dataset (2026-12-08): the feed resource
// keeps its id, but its file is now osy_gtfs.rar (a zip inside), and an "all resources" zip.
const osyBody = `{"success": true, "result": {"resources": [
 {"id": "119db488-16ea-4c76-b560-41c472872390", "name": "Ο.ΣΥ. GTFS", "format": "rar.",
  "url": "https://data.gov.gr/dataset/fb049bb1-aea6-4443-95fa-8b941dd6a057/resource/119db488-16ea-4c76-b560-41c472872390/download/osy_gtfs.rar"},
 {"id": "95df4dee-f9f4-464e-b4f0-300b38e09a70", "name": "Όλα τα δεδομένα πόρων", "url": "https://x/all.zip"}
]}}`

func TestResourceURLFollowsTheResourceID(t *testing.T) {
	u, err := ResourceURL([]byte(osyBody), Resource)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u, "/119db488-16ea-4c76-b560-41c472872390/download/osy_gtfs.rar") {
		t.Fatalf("url %q, want the .rar url of resource %s", u, Resource)
	}
}

func TestResourceURLRejects(t *testing.T) {
	for name, body := range map[string]string{
		"success false":    `{"success": false}`,
		"not json":         `<html>`,
		"resource missing": `{"success": true, "result": {"resources": [{"id": "other", "url": "https://x/a.zip"}]}}`,
		"empty url":        `{"success": true, "result": {"resources": [{"id": "` + Resource + `", "url": " "}]}}`,
	} {
		if u, err := ResourceURL([]byte(body), Resource); err == nil {
			t.Errorf("%s: accepted, url %q", name, u)
		}
	}
}

func TestFetchResourceURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/package_show" || r.Header.Get("User-Agent") != userAgent {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		w.Write([]byte(osyBody))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u, err := FetchResourceURL(ctx, srv.Client(), srv.URL+"/package_show", Resource)
	if err != nil || !strings.HasSuffix(u, "osy_gtfs.rar") {
		t.Fatalf("url %q, err %v", u, err)
	}
	// A CKAN failure is an error, never a guessed URL: the caller then keeps the published snapshot.
	if u, err := FetchResourceURL(ctx, srv.Client(), srv.URL+"/down", Resource); err == nil {
		t.Fatalf("HTTP 404 accepted, url %q", u)
	}
}

func TestPackageIsTheOSYDataset(t *testing.T) {
	if !strings.Contains(Package, "package_show?id=fb049bb1-aea6-4443-95fa-8b941dd6a057") {
		t.Fatalf("Package %q", Package)
	}
}
