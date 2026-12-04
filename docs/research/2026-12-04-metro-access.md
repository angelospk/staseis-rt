# Metro station access: entrances, walk times, line changes

Issue: [#203](https://github.com/angelospk/staseis-rt/issues/203). Data: `data/metro/`. Generator: `cmd/metroaccess/`.

## Why

`/v2/plan` adds a flat 120 s to every walk that starts or ends at a metro Stop (`stationExtra`
in `internal/plan/plan.go`). That is wrong both ways. An M2/M3 platform lies 18 to 32 m below
the street: the way down alone takes about 40 to 65 s. An M1 platform at grade needs a
footbridge or a stair, about 10 s. This work produces per-station numbers. It does not change
the planner yet (follow-up: replace `stationExtra` with `enter_s` / `exit_s`, and the flat
change time at an interchange with `transfer_s`).

## Model

All times round to 5 s. Constants are in `cmd/metroaccess/model.go`.

```
walk     = max(0, dist_to_station_point − 25 m) × 1.3 / 1.2 m/s
vertical = max(depth, 4 m) / 0.5 m/s
enter_s  = walk + 15 s gate + vertical + 30 s platform
exit_s   = walk + 10 s gate + vertical + 30 s platform
```

- `dist_to_station_point`: straight line from the OSM entrance node to the OSM station node
  (the middle of the platforms). The **station box** is a circle of 25 m round that point: an
  entrance inside it walks nothing. Outside it, the straight line counts ×1.3 for corridors and
  streets, at 1.2 m/s.
- Vertical speed 0.5 m/s: escalators go about 0.75 m/s along 30°, and many people walk on
  them; stairs and lifts are slower. One speed for all, on purpose.
- A station at grade (`depth_m` 0) still has a footbridge or an underpass: `depth` is floored at
  4 m (8 s).
- 30 s on the platform level: between the stairs and the boarding spot, in both directions.
- Entrances flagged `likely_duplicate` in `stations.json` are dropped (5 of 195). Entrances
  flagged `check` stay.
- **Fallback** for a planner with no entrances: `enter_s_median` and `exit_s_median`, the median
  of the entrances of the station. A station with no mapped entrance (10 of 67, mostly M1 and
  the M3 stations on the suburban line) uses the median entrance distance of all stations
  (41 m) in the same formula.
- **Interchange.** An entrance serves all lines of a station, so `enter_s` and `exit_s` are for
  the **deepest** platform (the safe side), and `by_line` gives the time to each platform.
  `platforms[]` has a median for each line.
- **Transfer** (`transfer_s`) between two platforms of one station goes by the concourse:

```
vertical   = |depth_a − concourse| + |depth_b − concourse|
transfer_s = 2 × 30 s platform (one walk on each platform) + corridor / 1.2 m/s + vertical / 0.5 m/s
```

  No timed figure for any interchange is published (searched: Attiko Metro, STASY, the Greek
  and English Wikipedia, press). `corridor_m` and `concourse_m` in `depths.json` are
  estimates; every transfer says `"source": "estimate"`. A test keeps each transfer within 60 s
  of leaving by an exit of one line, walking in the street (straight line × 1.3 at 1.2 m/s) and
  entering by an entrance of the other (the planner would take that way): it catches a gross
  error in a corridor, not a few seconds. Πειραιάς keeps its 180 m estimate: two buildings, and
  the walk goes through the M3 concourse.

## Inputs

- Entrances: OpenStreetMap, read from the Overpass API with the same two queries and the same
  steps as `seed/build.py` of the exodoi.staseis.gr project (ported to Go in
  `cmd/metroaccess/overpass.go`; a test compares it with build.py's output on a saved piece of
  a real answer, and on the whole real answer of 2026-12-01 it gave the same 67 stations and
  the same flags). People fix entrances on exodoi, the fixes reach OSM, and
  `go run ./cmd/metroaccess` picks them up. It needs no secret. A query retries 4 times per
  endpoint with 10, 30 and 60 s between tries, then goes to the kumi mirror. `-stations <path>`
  reads an exodoi `stations.json` instead (the repo is private; a URL there needs
  `GITHUB_TOKEN`). `input_sha256` is the hash of the stations and lines that were read; the
  date `generated` stays the same while the input does, so a weekly run with no OSM change
  changes no file.
- Depths: `data/metro/depths.json`, checked in, per station and per line, each with
  `depth_source` `sourced` (a URL) or `estimate` (a note). The generator stops when a station,
  a platform or an interchange has no entry, and when a stasy id is not in
  `internal/railgeo/stasy_stops.json`.
- Boarding stops: `data/metro/boarding.json`, built from the STASY GTFS by
  `go run ./cmd/metroaccess -refresh-boarding` (it downloads the catalogue files, 62 MB, and
  reads them with `rail.ParseSTASY`). It lists, for each station and line, the STASY `stop_id`s
  trains call at, one per direction where STASY splits a platform, with the most common
  headsign. `data/metro/stasy-stops.txt` is the STASY `stops.txt` cut down to those stops. The
  generator stops when a platform has no boarding stop or the table has a stop for a platform
  it does not know. Run the refresh when STASY adds or renumbers a stop.

## How to run

```
go run ./cmd/metroaccess                                  # entrances from Overpass
go run ./cmd/metroaccess -stations ~/metro-exits/seed/stations.json
go run ./cmd/metroaccess -refresh-boarding                # only when STASY changes its stops
go test ./cmd/metroaccess
STASY_DIR=<dir of the STASY GTFS> go test ./cmd/metroaccess   # also checks the whole feed
```

Outputs: `data/metro/access.json` and `data/metro/gtfs-pathways/{stops,pathways}.txt`.

## GTFS export

An overlay for planners that read pathways (MOTIS 2, OpenTripPlanner):

- `stops.txt`: one row per station (`location_type=1`, the `/v2` Stop id such as
  `stasy:συνταγμα-metro`), one per entrance (`location_type=2`, id
  `<stop id>:entrance:<osm id>`, `wheelchair_boarding` 1 for OSM `wheelchair=yes`, 2 for `no` or
  `limited`, 0 no information; an `elevator` tag alone gives 0) and one generic node per line platform (`location_type=3`, id
  `<stop id>:platform:<line>`). Entrances and nodes have the station as `parent_station`. A
  station with no mapped entrance (10) gets one entrance at its station point
  (`<stop id>:station-point:<osm id>`) with the median times, so every platform can be reached.
- `pathways.txt`: entrance → platform node = `enter_s`, platform node → entrance = `exit_s`
  (one directed pathway each, `pathway_mode=1`), one bidirectional pathway of `transfer_s`
  between the platform nodes of an interchange, and one bidirectional pathway of 1 s from each
  platform node to each STASY boarding stop of its line
  (`<node>:board:<stop_id>`; the platform time is already in `enter_s` and `exit_s`).

The boarding stops are the `stop_id`s of the STASY feed (the trains' direction is in `boarding.json`) (`233`, `234` for M2 at Σύνταγμα,
`235`, `236` for M3). They are not rows of this overlay: they live in the STASY `stops.txt`,
which carries the trips. A consumer loads both and the pathways resolve. The test checks that
every pathway end is an overlay stop or a stop of the STASY GTFS (the snapshot, and with
`STASY_DIR` the whole feed, where each boarding stop must also be called at by its line).

The overlay stops and pathways are not a feed of their own. Merge them into the full STASY
feed (the same dataset that carries the trips and the boarding stops) before an OpenTripPlanner-style
import. MOTIS/nigiri ignores `location_type` 2 and 3 and pathways, so the planner reads
`access.json` directly: the enter and exit medians for the walk to and from a station, and
`transfer_s` for an interchange.

Limits, stated plainly: I did not run MOTIS or OTP on it. The STASY stops have no
`parent_station`, so a router that expects the platform stop to sit under the station row
needs that link added on its side; the pathways already connect them.

## Interchanges today (5)

| Station | Lines | Corridor m | Vertical m | transfer_s |
|---|---|---|---|---|
| Αττική | M1 ↔ M2 | 80 | 18 | 165 |
| Μοναστηράκι | M1 ↔ M3 | 80 | 30 | 185 |
| Ομόνοια | M1 ↔ M2 | 90 | 16 | 165 |
| Πειραιάς | M1 ↔ M3 | 180 | 25 | 260 |
| Σύνταγμα | M2 ↔ M3 | 100 | 29 | 200 |

Σύνταγμα M2↔M3, Ομόνοια M1↔M2, Μοναστηράκι M1↔M3, Αττική M1↔M2, Πειραιάς M1↔M3 (the M3
extension of 2022 made Πειραιάς a real interchange). Others checked and **not** metro↔metro:
Δουκίσσης Πλακεντίας and Νερατζιώτισσα (suburban railway), Σταθμός Λαρίσης (intercity trains),
Φάληρο and Πειραιάς (tram). Σύνταγμα and Ομόνοια tram links are out of scope.

## Depth sources

Sourced (14 platforms):

- Σύνταγμα M2 17 m, M3 28 m; Μοναστηράκι M3 32 m: [Car & Motor, 2022](https://www.carandmotor.gr/nea/metro-se-ti-bathos-kinoyntai-oi-syrmoi-stin-athina);
  Μοναστηράκι also el.wikipedia ("αποβάθρες σε βάθος 32 μέτρα", M1 in an open cut far above).
- Κεραμεικός 21 m, Ελαιώνας 26 m, Αιγάλεω about 20 m: [Attiko Metro press release](https://www.emetro.gr/?p=5226).
- Χολαργός 22 m: [Attiko Metro](https://www.emetro.gr/?p=19668).
- el.wikipedia station articles: Μεταξουργείο 18, Άγιος Δημήτριος 18, Δάφνη 18, Πειραιάς M3 25,
  Αγία Βαρβάρα 20, Κορυδαλλός 26, Νίκαια 22 m.

Estimates: 57 platforms. Rules used: M2/M3 stations without a figure take 18 to 22 m (the
range the sourced neighbours give, and "20 to 30 m on average" of Car & Motor); Ακρόπολη,
Ευαγγελισμός, Πανόρμου, Χαλάνδρι 28 m and Αμπελόκηποι 26 m are put at the deep end because
they are known as deep stations, with no published figure. M1: underground stations 8 to 10 m,
stations in a cutting 5 to 6 m, stations at grade 0 (floored to 4 m in the model); Ομόνοια M1
uses the 8 m excavation depth of the 1930 station (el.wikipedia). M3 on the suburban line
(Παλλήνη, Κάντζα, Κορωπί, Αεροδρόμιο): 0. Δουκίσσης Πλακεντίας 15 m. Replace an estimate when
a figure appears: edit `depths.json`, rerun the generator.

The Ευαγγελισμός article says a new, deeper station part will be built; today's platforms are
the old ones.

## Per station

Snapshot of this run. `enter_s` and `exit_s` are medians over the entrances to that line's
platform. Entrances = entrances kept in the data (190 in all).

| Station | stasy id | Line | Depth m | Depth | Entr. | enter_s | exit_s |
|---|---|---|---|---|---|---|---|
| Πειραιάς | πειραιασ | M1 | 0 | estimate | 2 | 70 | 65 |
| Φάληρο | φαληρο | M1 | 5 | estimate | 7 | 55 | 50 |
| Μοσχάτο | μοσχατο | M1 | 0 | estimate | 3 | 75 | 70 |
| Καλλιθέα | καλλιθεα | M1 | 0 | estimate | 2 | 55 | 50 |
| Ταύρος-Ελευθέριος Βενιζέλος | ταυροσ | M1 | 0 | estimate | 2 | 55 | 50 |
| Πετράλωνα | πετραλωνα | M1 | 5 | estimate | 2 | 80 | 75 |
| Θησείο | θησειο | M1 | 6 | estimate | 2 | 75 | 70 |
| Μοναστηράκι | μοναστηρακι | M1 | 10 | estimate | 7 | 65 | 60 |
| Μοναστηράκι | μοναστηρακι | M3 | 32 | sourced: [Car &amp; Motor](https://www.carandmotor.gr/nea/metro-se-ti-bathos-kinoyntai-oi-syrmoi-stin-athina) | 7 | 110 | 105 |
| Ομόνοια | ομονοια | M1 | 8 | estimate | 9 | 90 | 85 |
| Ομόνοια | ομονοια | M2 | 20 | estimate | 9 | 115 | 110 |
| Βικτώρια | βικτωρια | M1 | 8 | estimate | 9 | 65 | 60 |
| Αττική | αττικη | M1 | 10 | estimate | 3 | 90 | 85 |
| Αττική | αττικη | M2 | 20 | estimate | 3 | 110 | 105 |
| Άγιος Νικόλαος | αγιοσ-νικολαοσ | M1 | 6 | estimate | 0 | 75 | 70 |
| Κάτω Πατήσια | κατω-πατησια | M1 | 6 | estimate | 0 | 75 | 70 |
| Άγιος Ελευθέριος | αγιοσ-ελευθεριοσ | M1 | 6 | estimate | 0 | 75 | 70 |
| Άνω Πατήσια | ανω-πατησια | M1 | 6 | estimate | 0 | 75 | 70 |
| Περισσός | περισσοσ | M1 | 6 | estimate | 0 | 75 | 70 |
| Πευκάκια | πευκακια | M1 | 0 | estimate | 0 | 70 | 65 |
| Νέα Ιωνία | νεα-ιωνια | M1 | 0 | estimate | 2 | 55 | 50 |
| Ηράκλειο | ηρακλειο | M1 | 0 | estimate | 2 | 55 | 50 |
| Ειρήνη | ειρηνη | M1 | 0 | estimate | 3 | 55 | 50 |
| Νερατζιώτισσα | νερατζιωτισσα | M1 | 0 | estimate | 3 | 100 | 95 |
| Μαρούσι | μαρουσι | M1 | 0 | estimate | 2 | 55 | 50 |
| ΚΑΤ | κατ | M1 | 0 | estimate | 0 | 70 | 65 |
| Κηφισιά | κηφισια | M1 | 0 | estimate | 1 | 55 | 50 |
| Ελληνικό | ελληνικο | M2 | 15 | estimate | 4 | 90 | 85 |
| Αργυρούπολη | αργυρουπολη | M2 | 18 | estimate | 4 | 105 | 100 |
| Άλιμος | αλιμοσ | M2 | 18 | estimate | 3 | 85 | 80 |
| Ηλιούπολη | ηλιουπολη | M2 | 18 | estimate | 2 | 95 | 90 |
| Άγιος Δημήτριος | αγ.-δημητριοσ | M2 | 18 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Άγιος_Δημήτριος) | 6 | 130 | 125 |
| Δάφνη | δαφνη | M2 | 18 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Δάφνη_(Μετρό_Αθήνας)) | 3 | 95 | 90 |
| Άγιος Ιωάννης | αγιοσ-ιωαννησ | M2 | 20 | estimate | 3 | 95 | 90 |
| Νέος Κόσμος | ν.κοσμοσ | M2 | 20 | estimate | 3 | 85 | 80 |
| Συγγρού-Φιξ | συγγρου-φιξ | M2 | 20 | estimate | 3 | 85 | 80 |
| Ακρόπολη | ακροπολη | M2 | 28 | estimate | 3 | 105 | 100 |
| Σύνταγμα | συνταγμα | M2 | 17 | sourced: [Car &amp; Motor](https://www.carandmotor.gr/nea/metro-se-ti-bathos-kinoyntai-oi-syrmoi-stin-athina) | 6 | 120 | 115 |
| Σύνταγμα | συνταγμα | M3 | 28 | sourced: [Car &amp; Motor](https://www.carandmotor.gr/nea/metro-se-ti-bathos-kinoyntai-oi-syrmoi-stin-athina) | 6 | 140 | 135 |
| Πανεπιστήμιο | πανεπιστημιο | M2 | 20 | estimate | 3 | 100 | 95 |
| Μεταξουργείο | μεταξουργειο | M2 | 18 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Μεταξουργείο_(Μετρό_Αθήνας)) | 2 | 115 | 110 |
| Σταθμός Λαρίσης | σ.-λαρισησ | M2 | 18 | estimate | 2 | 110 | 105 |
| Σεπόλια | σεπολια | M2 | 20 | estimate | 4 | 110 | 105 |
| Άγιος Αντώνιος | αγιοσ-αντωνιοσ | M2 | 18 | estimate | 2 | 110 | 105 |
| Περιστέρι | περιστερι | M2 | 18 | estimate | 3 | 105 | 100 |
| Ανθούπολη | ανθουπολη | M2 | 18 | estimate | 2 | 130 | 125 |
| Δημοτικό Θέατρο | δημοτικο-θεατρο | M3 | 20 | estimate | 5 | 115 | 110 |
| Πειραιάς | πειραιασ | M3 | 25 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Πειραιάς_(Μετρό_Αθήνας)) | 7 | 95 | 90 |
| Μανιάτικα | μανιατικα | M3 | 22 | estimate | 2 | 90 | 85 |
| Νίκαια | νικαια | M3 | 22 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Νίκαια_(Μετρό_Αθήνας)) | 4 | 95 | 90 |
| Κορυδαλλός | κορυδαλλοσ | M3 | 26 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Κορυδαλλός_(Μετρό_Αθήνας)) | 2 | 140 | 135 |
| Αγία Βαρβάρα | αγια-βαρβαρα | M3 | 20 | sourced: [el.wikipedia](https://el.wikipedia.org/wiki/Σταθμός_Αγία_Βαρβάρα_(Μετρό_Αθήνας)) | 4 | 95 | 90 |
| Αγία Μαρίνα | αγια-μαρινα | M3 | 22 | estimate | 3 | 120 | 115 |
| Αιγάλεω | αιγαλεω | M3 | 20 | sourced: [emetro.gr](https://www.emetro.gr/?p=5226) | 3 | 115 | 110 |
| Ελαιώνας | ελαιωνασ | M3 | 26 | sourced: [emetro.gr](https://www.emetro.gr/?p=5226) | 2 | 140 | 135 |
| Κεραμεικός | κεραμικοσ | M3 | 21 | sourced: [emetro.gr](https://www.emetro.gr/?p=5226) | 2 | 115 | 110 |
| Ευαγγελισμός | ευαγγελισμοσ | M3 | 28 | estimate | 2 | 115 | 110 |
| Μέγαρο Μουσικής | μεγαρο-μουσικησ | M3 | 25 | estimate | 3 | 100 | 95 |
| Αμπελόκηποι | αμπελοκηποι | M3 | 26 | estimate | 2 | 140 | 135 |
| Πανόρμου | πανορμου | M3 | 28 | estimate | 3 | 115 | 110 |
| Κατεχάκη | κατεχακη | M3 | 25 | estimate | 1 | 160 | 155 |
| Εθνική Άμυνα | εθνικη-αμυνα | M3 | 22 | estimate | 4 | 130 | 125 |
| Χολαργός | χολαργοσ | M3 | 22 | sourced: [emetro.gr](https://www.emetro.gr/?p=19668) | 4 | 110 | 105 |
| Νομισματοκοπείο | νομισματοκοπειο | M3 | 22 | estimate | 2 | 120 | 115 |
| Αγία Παρασκευή | αγια-παρασκευη | M3 | 22 | estimate | 3 | 90 | 85 |
| Χαλάνδρι | χαλανδρι | M3 | 28 | estimate | 2 | 115 | 110 |
| Δουκίσσης Πλακεντίας | δ.-πλακεντιασ | M3 | 15 | estimate | 9 | 175 | 170 |
| Παλλήνη | παλληνη | M3 | 0 | estimate | 0 | 70 | 65 |
| Παιανία-Κάντζα | καντζα | M3 | 0 | estimate | 0 | 70 | 65 |
| Κορωπί | κορωπι | M3 | 0 | estimate | 2 | 55 | 50 |
| Αεροδρόμιο | ελ.-βενιζελοσ | M3 | 0 | estimate | 0 | 70 | 65 |

## Known limits

- Entrance quality is whatever OSM has. 10 stations have no mapped entrance; their medians
  are model values. Fix entrances on exodoi.staseis.gr, then regenerate.
- The distance is to the OSM station point, not the real platform end. Stations are 100 m
  long; the 25 m box and the 30 s platform time absorb that.
- Step-free routing is not modelled: every pathway is a walkway, and an entrance with
  `wheelchair_boarding=2` still has its edges. A router that wants step-free paths needs
  elevator-only edges first.
- Lifts, closed entrances and night closures are not modelled. `elevator` and `wheelchair` are
  carried per entrance for a step-free mode.
- 57 of 71 platform depths are estimates; the `depth_source` field tells which.
