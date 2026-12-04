package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// writeGTFS writes the GTFS pathways overlay of the access data into dir: stops.txt (entrances,
// location_type 2, and one generic node per line platform, location_type 3, both with
// parent_station = the /v2 stasy Stop id) and pathways.txt (traversal_time in seconds).
//
// Entrance -> platform node is enter_s, platform node -> entrance is exit_s, one directed
// pathway each. Two platform nodes of one station are joined by one bidirectional pathway of
// transfer_s. The platform node is the place where the planner joins the boarding stops.
func writeGTFS(a *Access, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stops := [][]string{{"stop_id", "stop_name", "stop_lat", "stop_lon", "location_type", "parent_station", "wheelchair_boarding"}}
	paths := [][]string{{"pathway_id", "from_stop_id", "to_stop_id", "pathway_mode", "is_bidirectional", "traversal_time"}}

	nodeDone := map[string]bool{}
	node := func(st Station, line string) string {
		id := st.StasyID + ":platform:" + line
		if !nodeDone[id] {
			nodeDone[id] = true
			stops = append(stops, []string{id, st.NameEl + " " + line, ff(st.Lat), ff(st.Lon), "3", st.StasyID, ""})
		}
		return id
	}
	for _, st := range a.Stations {
		for _, e := range st.Entrances {
			eid := fmt.Sprintf("%s:entrance:%d", st.StasyID, e.OSMID)
			name := e.Name
			if name == "" {
				name = st.NameEl
			}
			stops = append(stops, []string{eid, name, ff(e.Lat), ff(e.Lon), "2", st.StasyID, wheelchair(e)})
			for _, l := range st.Lines {
				t := LineTimes{EnterS: e.EnterS, ExitS: e.ExitS}
				if e.ByLine != nil {
					t = e.ByLine[l]
				}
				n := node(st, l)
				paths = append(paths,
					[]string{eid + ":" + l + ":enter", eid, n, "1", "0", strconv.Itoa(t.EnterS)},
					[]string{eid + ":" + l + ":exit", n, eid, "1", "0", strconv.Itoa(t.ExitS)})
			}
		}
	}
	byID := map[string]Station{}
	for _, st := range a.Stations {
		for _, l := range st.Lines {
			byID[st.StasyID+"|"+l] = st
		}
	}
	for _, t := range a.Transfers {
		if t.FromLine > t.ToLine {
			continue // one bidirectional pathway per pair
		}
		from, to := byID[t.Station+"|"+t.FromLine], byID[t.Station+"|"+t.ToLine]
		paths = append(paths, []string{t.Station + ":transfer:" + t.FromLine + "-" + t.ToLine,
			node(from, t.FromLine), node(to, t.ToLine), "1", "1", strconv.Itoa(t.TransferS)})
	}
	if err := writeCSV(filepath.Join(dir, "stops.txt"), stops); err != nil {
		return err
	}
	return writeCSV(filepath.Join(dir, "pathways.txt"), paths)
}

func ff(v float64) string { return strconv.FormatFloat(v, 'f', 7, 64) }

// wheelchair is GTFS wheelchair_boarding: 1 step-free, 2 not, 0 unknown.
func wheelchair(e Entrance) string {
	switch {
	case e.Elevator || e.Wheelchair == "yes":
		return "1"
	case e.Wheelchair == "no" || e.Wheelchair == "limited": // GTFS has no "limited": the safe side
		return "2"
	}
	return "0"
}

func writeCSV(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.UseCRLF = false
	if err := w.WriteAll(rows); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
