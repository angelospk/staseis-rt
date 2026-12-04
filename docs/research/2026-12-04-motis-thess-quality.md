# MOTIS plans in Thessaloniki: why later than RAPTOR, and the fix

Issue: [#216](https://github.com/angelospk/staseis-rt/issues/216). Follow-up of #207.

## Method

The shadow replay of #207 (30 Thessaloniki pairs × 12:30/17:30/21:30 on 2026-12-04, plus 10 with
`last=true`; Athens 40 pairs, same times, plus 10 `last=true`) recorded RAPTOR's best arrival of each
query. A small Go program sent the same queries straight to MOTIS (`/api/v6/plan` on a1, the same
`numItineraries`, `Map` with the Athens metro times, the same `Select`) and compared best arrivals,
as the shadow log does (`delta_s`). With the production parameters it reproduced the shadow numbers
exactly (8 and 2 below). Full RAPTOR itineraries came from `transit-thess` (still on RAPTOR); each
RAPTOR walk was checked against an OSM walk from MOTIS between the same two points.

The gate counts the 90 / 120 `last=false` queries. For `last=true` the best arrival is not the
measure (an option that leaves later is better there), so those 20 were checked by the latest
departure instead.

## Why MOTIS was later (8 worst Thessaloniki queries)

| Query | MOTIS later | Cause | Closer to reality |
|---|---|---|---|
| Πυλαία → ΚΤΕΛ 12:30 | 20′ | Walk of 279 m (OSM 242 s): MOTIS rounds it up to 5 min, and nigiri reads the bus at 12:34:52 as 12:34, so it misses it; RAPTOR arrives with 0 s to spare. RAPTOR's later change walks 91 m where OSM has 232 m (two sides of a road) and is infeasible. | Neither: the first bus is catchable at a normal pace, the change is not |
| ΚΤΕΛ → Σταυρούπολη 21:30 | 17′ | RAPTOR walks 526 m (straight line ×1.3) out of the coach terminal; on OSM it is 802 m round the fence. | MOTIS |
| Νεάπολη → Θέρμη 12:30 | 15′ | Changes of 297 and 335 m (RAPTOR) are 427 and 493 m on OSM, and MOTIS by default links only stops within 100 m, so it had no such change at all. | RAPTOR's route, at MOTIS' OSM distances (routed transfers find it) |
| Θέρμη → Καλαμαριά 12:30 | 14′ | A same-stop change of 60 s (RAPTOR) against 2 min (MOTIS), then a 10′ headway. | MOTIS |
| Θέρμη → Σταυρούπολη 17:30 | 14′ | Two same-stop changes of 60 and 69 s in rush hour. | MOTIS |
| ΑΠΘ → Σταυρούπολη 12:30 | 12′ | Origin walk 667 m (RAPTOR) / 721 m (OSM) at 1.2 m/s, rounded up, misses the 83 by seconds. | Neither (seconds) |
| Σταυρούπολη → Χαριλάου 17:30 | 11′ | Two changes of 68 and 85 s. | MOTIS |
| Πυλαία → Νεάπολη 12:30 | 10′ | As the first row: the 279 m walk, rounded up. | RAPTOR (bus catchable) |

Stop times between the terminals are estimates spaced every ~50 s, and OASTH buses run late, so a
change of 60-70 s at the same stop is not a plan a rider can rely on: MOTIS' 2 min stays.

## The change: three query parameters

`internal/motis/client.go` now sends, with every plan:

- `useRoutedTransfers=true`, except in Athens: changes between stops on OSM streets, up to the
  import's `max_footpath_length` (15 min). Without it MOTIS links stops within
  `link_stop_distance` (100 m) and stops of the same name, and a footpath from a stop takes at least
  the stop's own change time. Athens keeps that: its metro stations carry their interchange time
  (3-5 min) in `transfers.txt`, and a routed change from the metro to a bus would skip it and take
  2 min plus the walk, less than leaving a deep station and walking (Σύνταγμα: exit 135 s). The
  interchange time is not the exit time either (Πειραιάς: 5 min against an exit of 90 s). Counting the enter/exit times on such changes is
  #217's ground.
- `minTransferTime=2`: a routed transfer is `ceil(walk / 60 s)` minutes with no floor (MOTIS
  `src/compute_footpaths.cc`), so a bus to a stop 5 m away took 1 min while the same stop takes 2
  (`default_transfer_time`). With this every change takes at least 2 min; interchanges with their own
  time in `transfers.txt` (Athens metro, 3-4 min) keep it.
- `pedestrianSpeed=1.33`: the street walks to and from the stops, and a walk-only answer, which
  MOTIS also uses to drop transit options slower than walking (the API default is 1.2 m/s,
  `include/motis/osr/parameters.h`). 1.33 m/s is the OpenTripPlanner default (4.8 km/h). Transfer
  times come from the import (1.2 m/s) and do not change.

No config or data change on a1; no restart. MOTIS v2.11.4 answers these in 20-40 ms on a1.

## Numbers (same queries, same MOTIS data)

`last=false` queries, MOTIS best arrival against RAPTOR's:

| | Thessaloniki later >1′ / >5′ / >10′ | Athens later >1′ / >5′ / >10′ | Athens earlier >1′ |
|---|---|---|---|
| Before (production parameters) | 36 / 15 / 8 of 90 | 27 / 13 / 2 of 120 | 32 |
| `useRoutedTransfers` only | 31 / 10 / 6 | 21 / 9 / 0 | 41 |
| `pedestrianSpeed=1.33` only | 24 / 10 / 5 | 16 / 10 / 2 | 60 |
| All three in both cities | 18 / 6 / 3 | 10 / 6 / 0 | 63 |
| **This change** (Athens without routed transfers) | **18 / 6 / 3** | **16 / 10 / 2** | 60 |

The 3 Thessaloniki queries still later by more than 10 min (Θέρμη → Σταυρούπολη 17:30,
Σταυρούπολη → Χαριλάου 17:30, Πολίχνη → Χαριλάου 12:30) all depend on RAPTOR's 60-85 s same-stop
changes: RAPTOR is not right there. Athens keeps the same 2 (no regression). `last=true`: in all 20 queries the latest option leaves at the
same time or later than before.

## Tried and left out

- **Round the exported GTFS times to the minute.** nigiri reads `HH:MM:SS` and drops the seconds
  (`src/loader/gtfs/parse_time.cc`), so 12:34:52 becomes 12:34. A test instance on a1 (port 8081,
  feeds with rounded times) gave Thessaloniki 3 and Athens 5 (from 2) queries later by >10′ with
  the production parameters, and Athens 1 with all three parameters. It moves arrivals later too,
  and it changes the export of every city; worth its own study, not needed for the gate.
- `numItineraries` ×2 and `searchWindow=3600`: no change.

## Citybus cities

No RAPTOR there, so MOTIS was compared with itself: 30 random stop pairs (1-8 km) × 08:00/15:00 UTC
in each of her, pat, ioa, vol, lra, kat, cha, xan (480 queries), the new parameters with and
without routed transfers. Routed transfers lost no answer, arrived later on 2 (none by more than
5 min), earlier on 52, and found an answer on 29 queries that had none (21 in Ξάνθη).

A second opinion (Gemini) agreed on the routed transfers and the 2 min changes, and preferred the
rounding to the faster walk. The rounding alone made Athens worse (2 → 5), so the walk speed stays.
