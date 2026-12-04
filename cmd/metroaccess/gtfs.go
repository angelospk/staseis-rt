package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// writeGTFS writes the GTFS pathways overlay of the access data into dir: stops.txt (the
// stations, location_type 1, id = the /v2 stasy Stop id; entrances, location_type 2; and one
// generic node per line platform, location_type 3; both with parent_station = the station) and
// pathways.txt (traversal_time in seconds). A station with no mapped entrance gets one entrance
// at its station point, with the median times, so every platform can be reached from the street.
//
// Entrance -> platform node is enter_s, platform node -> entrance is exit_s, one directed
// pathway each. Two platform nodes of one station are joined by one bidirectional pathway of
// transfer_s. A platform node is joined to each boarding stop of its line in the STASY GTFS
// (one stop_id per direction where STASY splits a platform) by a bidirectional pathway of 1 s:
// the platform time is already in enter_s and exit_s. Those stops are not in this overlay; they
// are in the STASY feed that carries the trips.
func writeGTFS(a *Access, b *Boarding, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	stops := [][]string{{"stop_id", "stop_name", "stop_lat", "stop_lon", "location_type", "parent_station", "wheelchair_boarding"}}
	paths := [][]string{{"pathway_id", "from_stop_id", "to_stop_id", "pathway_mode", "is_bidirectional", "traversal_time"}}

	stationDone := map[string]bool{}
	for _, st := range a.Stations {
		if !stationDone[st.StasyID] {
			stationDone[st.StasyID] = true
			stops = append(stops, []string{st.StasyID, st.NameEl, ff(st.Lat), ff(st.Lon), "1", "", ""})
		}
	}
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
		for _, l := range st.Lines {
			node(st, l) // also a platform with no mapped entrance: its boarding stops are linked below
		}
		if len(st.Entrances) == 0 {
			// No entrance is mapped: an entrance at the station point, with the median times.
			eid := fmt.Sprintf("%s:station-point:%d", st.StasyID, st.OSMID)
			stops = append(stops, []string{eid, st.NameEl, ff(st.Lat), ff(st.Lon), "2", st.StasyID, "0"})
			for _, p := range st.Platforms {
				n := node(st, p.Line)
				paths = append(paths,
					[]string{eid + ":" + p.Line + ":enter", eid, n, "1", "0", strconv.Itoa(p.EnterSMedian)},
					[]string{eid + ":" + p.Line + ":exit", n, eid, "1", "0", strconv.Itoa(p.ExitSMedian)})
			}
		}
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
	for _, bs := range b.Stops {
		n := bs.StasyID + ":platform:" + bs.Line
		paths = append(paths, []string{n + ":board:" + bs.StopID, n, bs.StopID, "1", "1", "1"})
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
	case e.Wheelchair == "no" || e.Wheelchair == "limited": // an explicit tag wins; GTFS has no "limited": the safe side
		return "2"
	case e.Wheelchair == "yes": // an elevator tag alone is not a step-free route to the platform
		return "1"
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
