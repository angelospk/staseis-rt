# MOTIS 2 spike on `a1` (2026-12-04)

Issue: #202. Question: with the new Oracle host `a1` (2 OCPU / 12 GB, arm64), should MOTIS 2
replace the in-house RAPTOR behind `/v2/plan` (plan C), or do we finish plan A (own RAPTOR + the
in-process OSM foot graph, D4 = A on 2026-12-02)?

This was a spike. Nothing in production changed. MOTIS runs on `a1` and listens on
`127.0.0.1:8080` only; I reached it through an ssh tunnel.

## Verdict

**Recommendation: C, MOTIS 2 as the engine behind `/v2/plan`, with the in-house RAPTOR kept as
the fallback.** It fits `a1` easily (import 47 s / 1.46 GB peak, 415 MB steady, p95 79 ms), it
plans all 30 cities in one process today, and its answers are as good as today's planner (Thessaloniki, same GTFS on both
sides: median +0.6 min; Athens: median 2.4 min earlier, mostly from metro rules and older bus
data, see section 3; walks longer because they follow real streets).
It already has what the big apps show and plan A would build one by one: street walks with turns,
alternatives, `arriveBy`, any day, wheelchair, GTFS-RT. Estimate: 8.5-10.5 days for C against
8.5 days for A to reach street walking only. The weak points of C are station entrances (nigiri
ignores them, section 6), points with no OSM foot path (no answer, a fallback is needed) and one
more host in the request path.

## 1. Setup

| Item | Value |
|---|---|
| MOTIS | v2.11.4 (2026-10-21), release binary `motis-linux-arm64.tar.bz2`, no docker |
| Host | `a1`, Ubuntu 24.04 aarch64, 2 OCPU / 12 GB, no swap |
| OSM | Geofabrik `greece-latest.osm.pbf` (344 MB), cut with `osmium extract -s smart` to 25 boxes (the stops of every feed + 3 km, overlapping boxes merged): 120 MB |
| Config | `street_routing: true`, `osr_footpath: true` (transfers routed on OSM), `geocoding: true`, `reverse_geocoding: true`, no tiles, `first_day: 2026-12-01`, `num_days: 60` |
| Datasets | 31 GTFS feeds, see below |

The data:

| Dataset | Source | Change needed |
|---|---|---|
| `athens-oasa` | data.gov.gr `osy_gtfs.zip` (the file `internal/upstreamgtfs` reads) | Expired on 2026-10-06. `calendar.txt` `end_date` moved to 2027-02-28 (same weekday patterns). Production uses OASA's daily schedule instead (§9 Data), so MOTIS has the GTFS times, not the daily-schedule times. |
| `athens-stasy` | Growthfund CKAN, loose `.txt` files (the files `internal/rail/stasy.go` reads) | Expired on 2026-10-31, `calendar_dates.txt` only. Per weekday, the date with the most trips stands in for every date of that weekday (as `stasy.go` does). 11,290 of 69,845 trips kept. |
| `thess-oasth` | data.gov.gr CKAN, slice `20261120_gtfs.zip` (valid to 2026-12-10) | none |
| `cb-<city>` × 28 | citybus.gr has no GTFS. I converted the `static.json` (RawCity) of each city, copied read-only from the `atrt-citybus` volume on `vps-atrt` | Throwaway converter (about 150 lines of Python), the same rules as `internal/citybus/model.go`: weekly timetable, one service per weekday. Stops without a time are dropped from a trip. 53,606 trips; Skiathos lost 658 trips (times that go back). |
| Proastiakos | none: staseis-rt reads railway.gov.gr / mpass boards, there is no GTFS | not in MOTIS |
| GTFS-RT | none: staseis-rt publishes vehicle positions only, MOTIS needs TripUpdates | not tested |

The converter and the calendar fix are not in this PR. They are spike tools; plan C would
replace them with a GTFS export inside staseis-rt (section 5).

## 2. Resources (measured on `a1`)

| Measure | Value |
|---|---|
| Import (`motis import`, all 31 feeds + OSM cut) | **47 s** wall, 143 % CPU, **peak RSS 1.46 GB** (`/usr/bin/time -v`) |
| `osmium extract` (once per OSM refresh) | 31 s, peak RSS 4.0 GB |
| Data dir | 625 MB (`osr` 174 MB, `tt.bin` + `tt_ext.bin` 172 MB, `adr` 61 MB, logs 152 MB); 1.3 GB with the inputs |
| Server RSS | 229 MB after start, **415 MB** after 960 plans (VmHWM 425 MB), no swap |
| Idle CPU | 0 ticks in 60 s |
| Latency on the box, 480 plans (40 pairs × 6 times × 2 days), `numItineraries=3` | 1 at a time: **p50 35 ms, p95 79 ms**, max 121 ms, 26 plans/s. 4 at a time: p50 73 ms, p95 141 ms, 52 plans/s |

For comparison: today's planner on Athens (`BenchmarkPlan`) and R1's foot graph (Attica 17.3 MB
heap) both fit in the existing containers. MOTIS needs its own 0.5 GB process and a 1.5 GB import
window; `a1` has 11 GB free, so that is not a limit any more.

## 3. Comparison with `/v2/plan`

Run on 2026-12-04 at 03:1x Athens time, for the service day 2026-12-04 (Friday), at 08:00 and
17:30: 25 Athens pairs, 8 Thessaloniki pairs, 7 Heraklion/Patras pairs (40 pairs × 2 times = 80
queries). Points are landmarks (squares, campuses, ports, the airport), not stops. Production:
`/v2/plan?after=<T>&n=3`; MOTIS: `/api/v6/plan?time=<T>&numItineraries=3`. Per query I take
each planner's option with the earliest arrival. Script and raw responses: see Reproduce.

| | Athens (50) | Thessaloniki (16) |
|---|---|---|
| Arrival, MOTIS − production, median | **−2.4 min** | **+0.6 min** |
| MOTIS ≥ 5 min earlier / ≥ 5 min later | 18 / 5 | 0 / 3 |
| Walk, MOTIS − production, median | +109 m | +5 m |
| Answers | both 50/50 | both 16/16 |

Over all 66: within ±4 min 40, MOTIS more transfers 15, fewer 6. Heraklion/Patras: production has
no `/v2/plan` for citybus yet (404; #198 is at C1), MOTIS answered 12 of 14; the 2 misses are the
Heraklion airport point (section 4). The 12 answers use the lines a local would take (Heraklion
11, 20, 06; Patras 602, 303, 609).

Why they differ (checked on the raw responses):

- **Athens, MOTIS earlier.** Two causes. (1) Metro: production adds 120 s to every walk that
  starts or ends at a metro stop and 120 s per metro change; MOTIS adds only its 2 min change time
  and nothing for station access. 46 of the 50 Athens best options use the metro. With the deep
  M2/M3 stations, both are wrong in different ways; the metro-access data (section 6) fixes it.
  (2) Data: production plans OASA buses on the daily schedule; MOTIS here has the expired October
  GTFS, so bus times differ (for example Acharnes: production Α10, MOTIS Β10 or 755). This is a
  spike artefact; plan C would feed MOTIS the daily schedule (section 5).
- **Thessaloniki, same GTFS on both sides, nearly equal.** The 3 cases where MOTIS is 9-18 min
  later are tight connections production allows and MOTIS does not: a 1 min change at the same
  stop (production's buffer is 60 s, MOTIS's default is 2 min), and a 3.4 min walk to a bus 3 min
  away (nigiri stores minutes, production seconds). Production's options are legal by its rules
  but risky for a rider; MOTIS's are safer.
- **Walks are longer in MOTIS** because they follow the streets; production counts straight line
  × 1.3. In Athens the median difference is +109 m. MOTIS also returns the path and the turns.

Nothing absurd on either side in the 80 queries (read by hand): no loops, no walk over 1.9 km,
no ride the wrong way. In 4 of 50 Athens queries the earliest MOTIS option has 4 rides where production
has 2 or 3 and arrives 4-14 min later (Galatsi → Nea Smyrni twice, Kypseli → P. Faliro,
Zografou → Kallithea). That is my earliest-arrival pick; MOTIS also returns the fewer-ride
options, and a proxy would rank them the way §9 does. Client latency from the mini PC: production p50 537 ms / p95 838 ms
(over Cloudflare); MOTIS p50 300 ms / p95 421 ms (over an ssh tunnel to Frankfurt; 35/79 ms on
the box).

<details><summary>All 66 Athens and Thessaloniki queries (minutes after T / transfers / walk m / lines)</summary>

| time | city | from → to | production | MOTIS | Δ arrival min |
|---|---|---|---|---|---|
| 08:00 | athens | syntagma → kifisia | 53 / 1 / 464 / M2 M1 | 47 / 1 / 678 / M2 M1 | -6 |
| 08:00 | athens | piraeus → oaka | 73 / 1 / 1395 / M3 M1 | 84 / 1 / 1895 / M3 602 | +10 |
| 08:00 | athens | glyfada → syntagma | 43 / 1 / 759 / 122 M2 | 43 / 1 / 1112 / 122 M2 | -1 |
| 08:00 | athens | peristeri → zografou | 55 / 2 / 841 / M2 M3 250 | 66 / 1 / 1294 / M2 608 | +11 |
| 08:00 | athens | kallithea → chalandri | 62 / 2 / 1179 / M1 M3 421 | 62 / 2 / 1007 / M1 M3 421 | -1 |
| 08:00 | athens | airport → syntagma | 76 / 0 / 202 / M3 | 76 / 0 / 318 / M3 | -1 |
| 08:00 | athens | kypseli → pfaliro | 59 / 1 / 706 / 022 Α2 | 53 / 2 / 1019 / 054 M2 Α2 | -7 |
| 08:00 | athens | ilioupoli → monastiraki | 34 / 2 / 182 / 201 M2 M3 | 46 / 2 / 785 / 164 M2 M3 | +12 |
| 08:00 | athens | nsmyrni → ampelokipoi | 39 / 1 / 456 / T6 M3 | 38 / 1 / 728 / T6 M3 | -1 |
| 08:00 | athens | aigaleo → agparaskevi | 41 / 1 / 545 / M3 Α5 | 39 / 1 / 445 / M3 308 | -3 |
| 08:00 | athens | pagrati → piraeus | 49 / 0 / 1397 / M3 | 48 / 2 / 1211 / 214 M3 229 | -2 |
| 08:00 | athens | nikaia → kifisia | 71 / 1 / 607 / M3 M1 | 63 / 1 / 620 / M3 M1 | -9 |
| 08:00 | athens | elliniko → galatsi | 68 / 2 / 1063 / M2 M3 036 | 62 / 1 / 1282 / M2 622 | -6 |
| 08:00 | athens | vari → syntagma | 61 / 1 / 539 / 171 M2 | 57 / 1 / 625 / 171 M2 | -5 |
| 08:00 | athens | acharnes → monastiraki | 58 / 1 / 370 / Α10 M1 | 51 / 1 / 428 / Β10 M1 | -8 |
| 08:00 | athens | keratsini → holargos | 61 / 1 / 410 / 841 M3 | 50 / 1 / 590 / 841 M3 | -12 |
| 08:00 | athens | petroupoli → glyfada | 81 / 2 / 1076 / 700 M2 171 | 80 / 2 / 1038 / 700 M2 122Θ | -1 |
| 08:00 | athens | vyronas → peristeri | 49 / 1 / 1208 / 204Β M2 | 43 / 1 / 837 / 204Β M2 | -6 |
| 08:00 | athens | zografou → kallithea | 61 / 1 / 252 / Ε90 040 | 58 / 3 / 991 / 608 M3 M2 040 | -4 |
| 08:00 | athens | chalandri → piraeus | 62 / 1 / 774 / 461 M3 | 59 / 2 / 867 / 461 M3 904 | -3 |
| 08:00 | athens | oaka → elliniko | 72 / 1 / 1308 / M1 M2 | 77 / 2 / 1479 / 550 M3 M2 | +5 |
| 08:00 | athens | galatsi → nsmyrni | 71 / 2 / 867 / 608 M2 T6 | 57 / 3 / 588 / 608 M1 M2 T6 | -14 |
| 08:00 | athens | holargos → airport | 61 / 0 / 244 / M3 | 59 / 0 / 395 / M3 | -2 |
| 08:00 | athens | monastiraki → vyronas | 31 / 1 / 513 / M3 203 | 34 / 2 / 511 / M3 224 140 | +2 |
| 08:00 | athens | kifisia → aigaleo | 59 / 1 / 364 / M1 M3 | 53 / 1 / 370 / M1 M3 | -6 |
| 08:00 | thess | aristotelous → kalamaria | 31 / 0 / 257 / 05A | 32 / 0 / 302 / 05A | +1 |
| 08:00 | thess | ktelmak → auth | 30 / 0 / 620 / 02K | 30 / 0 / 596 / 02K | +0 |
| 08:00 | thess | evosmos → whitetower | 44 / 2 / 927 / 01 56A 39 | 44 / 2 / 961 / 01 83 05 | +0 |
| 08:00 | thess | toumba → thessrail | 34 / 0 / 709 / 02K | 34 / 1 / 762 / 58 03K | +0 |
| 08:00 | thess | pylaia → neapoli | 41 / 1 / 1157 / 58 83M | 51 / 1 / 1015 / 58 83B | +9 |
| 08:00 | thess | stavroupoli → kalamaria | 42 / 2 / 1100 / 83 39 05A | 60 / 2 / 1584 / 83 39 33 | +18 |
| 08:00 | thess | auth → evosmos | 44 / 2 / 804 / 02K 09 01 | 54 / 1 / 578 / 02K 21 | +9 |
| 08:00 | thess | thessrail → pylaia | 47 / 1 / 316 / 02K 58 | 47 / 1 / 333 / 02K 58 | +0 |
| 17:30 | athens | syntagma → kifisia | 53 / 1 / 464 / M3 M1 | 52 / 1 / 629 / M3 M1 | -2 |
| 17:30 | athens | piraeus → oaka | 73 / 1 / 1435 / 915 M1 | 80 / 2 / 1476 / 20 M1 444 | +6 |
| 17:30 | athens | glyfada → syntagma | 49 / 1 / 909 / 122 M2 | 45 / 1 / 1112 / 122 M2 | -5 |
| 17:30 | athens | peristeri → zografou | 60 / 2 / 1039 / M2 M3 250 | 52 / 2 / 703 / M2 M3 250 | -8 |
| 17:30 | athens | kallithea → chalandri | 68 / 2 / 457 / 5 M3 421 | 58 / 2 / 1007 / M1 M3 421 | -10 |
| 17:30 | athens | airport → syntagma | 46 / 0 / 202 / M3 | 46 / 0 / 318 / M3 | -1 |
| 17:30 | athens | kypseli → pfaliro | 65 / 1 / 905 / 2 T6 | 53 / 3 / 1023 / 2 M1 M2 Α2 | -13 |
| 17:30 | athens | ilioupoli → monastiraki | 39 / 2 / 182 / 201 M2 M3 | 33 / 2 / 983 / 164 M2 M3 | -7 |
| 17:30 | athens | nsmyrni → ampelokipoi | 36 / 2 / 483 / T6 M2 M3 | 35 / 1 / 728 / T6 M3 | -1 |
| 17:30 | athens | aigaleo → agparaskevi | 43 / 1 / 501 / M3 308 | 39 / 1 / 445 / M3 308 | -4 |
| 17:30 | athens | pagrati → piraeus | 44 / 1 / 489 / 203 M3 | 48 / 2 / 525 / 203 M3 906 | +3 |
| 17:30 | athens | nikaia → kifisia | 71 / 1 / 607 / M3 M1 | 65 / 1 / 620 / M3 M1 | -6 |
| 17:30 | athens | elliniko → galatsi | 61 / 1 / 432 / M2 608 | 66 / 1 / 442 / M2 608 | +4 |
| 17:30 | athens | vari → syntagma | 65 / 1 / 539 / 171 M2 | 60 / 1 / 641 / 171 M2 | -5 |
| 17:30 | athens | acharnes → monastiraki | 64 / 1 / 370 / Α10 M1 | 53 / 1 / 621 / 755 M1 | -12 |
| 17:30 | athens | keratsini → holargos | 60 / 1 / 790 / 842 M3 | 61 / 1 / 870 / 842 M3 | +1 |
| 17:30 | athens | petroupoli → glyfada | 82 / 2 / 1061 / 700 M2 171 | 88 / 2 / 1038 / 700 M2 122Θ | +6 |
| 17:30 | athens | vyronas → peristeri | 58 / 1 / 1208 / 203 M2 | 52 / 1 / 609 / 211 M2 | -7 |
| 17:30 | athens | zografou → kallithea | 41 / 1 / 252 / Ε90 040 | 42 / 0 / 978 / Ε90 | +0 |
| 17:30 | athens | chalandri → piraeus | 63 / 1 / 539 / 421 M3 | 63 / 2 / 1274 / 451 M3 218 | -1 |
| 17:30 | athens | oaka → elliniko | 72 / 1 / 1308 / M1 M2 | 68 / 2 / 1479 / 550 M3 M2 | -5 |
| 17:30 | athens | galatsi → nsmyrni | 69 / 2 / 803 / 608 M1 218 | 63 / 3 / 588 / 608 M1 M2 T6 | -7 |
| 17:30 | athens | holargos → airport | 67 / 0 / 244 / M3 | 65 / 0 / 395 / M3 | -2 |
| 17:30 | athens | monastiraki → vyronas | 30 / 1 / 588 / M3 203 | 31 / 1 / 518 / M3 203 | +0 |
| 17:30 | athens | kifisia → aigaleo | 56 / 1 / 364 / M1 M3 | 55 / 1 / 370 / M1 M3 | -1 |
| 17:30 | thess | aristotelous → kalamaria | 17 / 1 / 338 / 39 06Α | 18 / 1 / 542 / 39 06Α | +1 |
| 17:30 | thess | ktelmak → auth | 32 / 0 / 620 / 02K | 33 / 0 / 596 / 02K | +0 |
| 17:30 | thess | evosmos → whitetower | 40 / 2 / 573 / 01 83 15 | 41 / 1 / 1003 / 01 83 | +0 |
| 17:30 | thess | toumba → thessrail | 34 / 0 / 709 / 45 | 36 / 1 / 484 / 12 03K | +2 |
| 17:30 | thess | pylaia → neapoli | 55 / 1 / 923 / 58 57 | 57 / 1 / 1015 / 58 83M | +1 |
| 17:30 | thess | stavroupoli → kalamaria | 57 / 2 / 1042 / 27 39 06Α | 58 / 2 / 1036 / 83 39 06Α | +1 |
| 17:30 | thess | auth → evosmos | 55 / 1 / 1174 / 83B 32 | 55 / 1 / 625 / 83B 32 | +0 |
| 17:30 | thess | thessrail → pylaia | 45 / 1 / 501 / 01X 58 | 45 / 1 / 333 / 01X 58 | +0 |

</details>


## 4. What MOTIS gives that `/v2/plan` lacks

Checked on the responses of this spike:

- **Walk legs along streets** (`legGeometry`, encoded polyline) and **turn-by-turn steps**
  (`steps[]`: `relativeDirection`, `distance`, `streetName`, levels). `/v2/plan` draws a straight
  line and counts straight line × 1.3.
- **Routed transfers** (`osr_footpath`): the walk between two stops follows the streets.
- **More options per query** and paging (`pageCursor`), `arriveBy`, `searchWindow`, any date in
  the loaded window. `/v2/plan` has only `after`/`last` on the current service day (§9 "Not in
  rev 16").
- **Wheelchair profile** (`pedestrianProfile=WHEELCHAIR`, uses OSM `wheelchair`, elevators,
  levels), bike, car, rental (GBFS).
- **GTFS-RT TripUpdates and alerts** per dataset (`rt:` in the config). We do not publish
  TripUpdates yet; with them MOTIS would plan on live delays.
- **Geocoding** (`/api/v1/geocode`, `reverse-geocode`) on the same OSM data.
- **One process for all 30 cities**: the citybus cities cost about nothing more (the import
  measured above has all 28 in it).

What MOTIS does not do (seen in this spike):

- **A point with no foot path in OSM gets no plan.** Heraklion airport (35.3397, 25.1745, inside
  the fenced area) as a destination: 0 itineraries, also with `maxPreTransitTime=1800` and a 1 h
  window. 200 m south (35.3380, 25.1745): a plan with a 905 m walk. `/v2/plan` never fails this
  way (straight line). A proxy needs a fallback: retry with the nearest stop, or answer from the
  in-house planner.
- **No station entrances or pathways** (section 6).
- **No Proastiakos** until someone writes a GTFS for it.

## 5. Work estimate: plan C against the rest of plan A

Days include the × 1.5 margin. The spike lowered the C estimate from 10-15 days (study,
2026-12-01) because the arm64 binary works, the import is short, the memory fits and the data
conversion is proven.

**Plan C: MOTIS behind `/v2/plan`**

| Slice | Work | Days |
|---|---|---|
| C-GTFS | staseis-rt writes one GTFS per city per day from the model it already holds: OASA daily schedule (not the expired GTFS), STASY typical day, Proastiakos boards, citybus weekly timetable. `trip_id` = the staseis Run id and `stop_id` = the staseis Stop id, so a plan's rides map back to `/v2/runs/{id}` and the live state with no lookup table. | 3 |
| C-HOST | `a1`: systemd unit, daily import into a new dir + swap + restart (47 s import, a few s gap; or two ports), health check, tailnet (Tailscale is not on `a1` yet) | 1.5 |
| C-PROXY | `/v2/plan` handler calls MOTIS v6 and maps to §9: legs, polyline decode to `shape`, walk `distance_m`, `lines`/`stops` from the staseis model, errors, cache. Fallback to the in-house planner when MOTIS is down or returns nothing (the airport case). Contract rev: street walk `shape` (§9 already allows it), optional `steps`. | 3 |
| C-METRO | metro entrances and access times (section 6): a workaround inside MOTIS or an upstream change | 1-3 |
| **Total** | | **8.5-10.5** |

Running cost: one 0.5 GB process on `a1`, a dependency from the mini PC (Athens) and `vps-atrt`
(Thessaloniki, citybus) to `a1`, one more thing to update (MOTIS releases about monthly).

**Plan A: the rest (R2-R5 and the citybus slices C2-C5 of the study)**

| Slice | Work | Days |
|---|---|---|
| R2 | build-time stop-to-stop footpaths on the foot graph | 1 |
| R3 | access/egress Dijkstra ≤ 1000 m, street `shape` on walk legs, p95 ≤ 100 ms | 1.5 |
| R4 | Athens behind the memory gate | 1 |
| C2-C5 | planner for the 28 citybus cities, waves | 4 |
| Metro access | use the metro-access JSON in walks and transfers (section 6) | 1 |
| **Total for parity on walking** | | **8.5** |

Plan A then still lacks what section 4 lists: turn-by-turn, `arrive_by`, other days, wheelchair,
more options, live delays in plans. Each is its own work on our side (turn-by-turn about 2 days on
the foot graph; `arrive_by` a reverse RAPTOR, about 2 days; live delays need TripUpdates either
way).

## 6. Metro station access (entrances, pathways)

A separate worker builds per-station data for the Athens metro (branch `t3/metro-access`):
entrances from exodoi.staseis.gr (`~/metro-exits`, `seed/stations.json`) and OSM
`subway_entrance`, street-to-platform time per entrance, and change times at interchanges.
M2 and M3 stations are deep, so the flat 120 s of §9 is too short.

**MOTIS cannot take this as GTFS entrances and pathways.** Checked in nigiri (MOTIS's timetable
core) at source: `src/loader/gtfs/stop.cc` skips every stop with `location_type` 2 (entrance) or
3 (generic node) at import, and `pathways` appears only in `translations.cc` (translated names).
`traversal_time` is never read. Street routing starts and ends at the platform's own coordinate
(`get_loc` in MOTIS `src/endpoints/routing.cc`), and there is no per-stop access time.

What MOTIS does take:

- **Interchange times: yes.** `transfers.txt` `min_transfer_time` between the platform stops of
  two lines (transfer_type 2) becomes a footpath of that duration. The metro-access change times
  map onto this directly.
- **Entrance access: only by a trick.** Export each entrance as an ordinary stop
  (`location_type` 0, no trips) and put a `transfers.txt` row entrance → platform with the
  traversal time. The street walk then ends at the entrance stop and the transfer adds the
  minutes. Two risks, not tested in this spike: the router can still reach the platform stop
  straight from the street (its coordinate is on the surface), which skips the entrance; and
  `link_stop_distance` / `osr_footpath` add their own short footpaths between the entrance and the
  platform. Both need a test before C relies on it. The clean fix is pathways support in nigiri
  (upstream work, not ours to schedule).

**How plan A uses it:** the planner is ours, so the data goes in directly. The access walk to a
metro stop ends at the nearest entrance on the foot graph, plus that entrance's street-to-platform
time; the egress walk is the same in reverse; a change between two lines at an interchange takes
the measured change time instead of 120 s. The walk `shape` can end at the entrance the rider
should use. About 1 day once R3 is in.

## 7. Recommendation

**C, in this order:**

1. **C-GTFS first** (3 days): staseis-rt exports a GTFS per city per day from its own model, with
   staseis Run and Stop ids. It is needed by C, and it is useful alone (a public GTFS for the 28
   citybus cities, a check on our model). It also replaces the two spike tools.
2. **C-HOST + C-PROXY** (4.5 days): MOTIS on `a1` under systemd with a daily import and Tailscale;
   `/v2/plan` calls it and falls back to the in-house planner on error, timeout or no answer.
   Contract §9: walk `shape` along streets (already allowed), new optional `steps`.
3. **Metro access** (1-3 days): `transfers.txt` change times at once; test the entrance-as-stop
   trick; if it fails, add the access time in the proxy as a stopgap and propose pathways support
   upstream.
4. Stop plan A after R1: R2-R4 and C2-C5 of the study are not needed. The foot graph (R1) stays
   useful for offline and for the fallback walk.

Trade-offs, so the choice is clear:

| | A (own RAPTOR + foot graph) | C (MOTIS 2) |
|---|---|---|
| Days to street walking in all cities | 8.5 | 8.5-10.5 |
| Turn-by-turn, `arrive_by`, other days, wheelchair, alternatives | each its own work (2+ days each) | included |
| Live delays in plans | own work | needs our TripUpdates; then included |
| Metro entrances / deep stations | direct, our code | workaround or upstream patch |
| Hosts in a plan request | the city's own container | + `a1` (Frankfurt), fallback to A's planner |
| Memory | +17 MB per big city in the existing containers | 0.5 GB on `a1` (+1.5 GB during import) |
| Control and debugging | full | MOTIS is C++ we do not own; MIT, active, monthly releases |
| Offline in the app | neither: needs an on-device planner; A's small data files are a better start | |

**The one decision for Άγγελος:** is `a1` acceptable as a production dependency of the planner
(with the in-house planner as fallback when it is down)? Yes: go C. No: finish A (R2-R4, C2-C5)
and keep MOTIS as a test oracle for planner quality.

## Reproduce

On `a1` (`~/motis`): `./motis import` (reads `config.yml`, writes `data/`), then
`./motis server` (127.0.0.1:8080). From the mini PC:
`ssh -f -N -L 127.0.0.1:18080:127.0.0.1:8080 a1`, then

```
curl -s "http://127.0.0.1:18080/api/v6/plan?fromPlace=37.9755,23.7348&toPlace=38.0739,23.8113&time=2026-12-04T08:00:00%2B02:00&numItineraries=3"
```

The spike tools (citybus converter, calendar fix, OSM boxes, pairs, compare, summary) are in
`/tmp/motis-spike/tools` on the mini PC and in `~/motis` on `a1`; they are throwaway and not part
of this PR.
