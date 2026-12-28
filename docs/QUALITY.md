# Quality of service: status per city

The single place to learn what we measure about bus service quality, what each city gets,
what the user sees, and what comes next. **Keep it current.** Any change to stats, quality
measures or their display updates this file in the same PR or commit (see "How to update").

Last update: 2026-12-28 (`segspeed` Greek public holidays → Sunday slot & same-day-type fallback #281; arrival range on Athens stop boards #269; private Athens GPS archive #264; day validity flags, time bands and line reliability #265–#267).

## Sources

- **TCQSM 4th edition** (Transit Capacity and Quality of Service Manual, TCRP Research Report
  262, 2026, doi 10.17226/29449). Pre-publication draft, text on the mini PC at
  `~/docs/tcqsm-4th-ed-29449.md`. Chapter 5: Exhibit 5-6 (frequency), 5-8 (on-time), 5-9
  (headway adherence), Eq. 5-1 (wait time).
- A call with a transit-operations researcher (2026-11-12). Advice: measure headway
  regularity on frequent lines and schedule adherence on sparse ones; show delay per
  stop-to-stop segment as a coloured strip; for transfers, list every departure passively and
  never ask which bus the user wants (privacy). He offered to share formulas, and asked for
  inter-stop travel times on line 608 (for his simulator).

## Measures (definitions used in the code)

| Measure | Applies to | Definition | Field (daily stats) |
|---|---|---|---|
| Headway regularity | lines with a mean observed headway ≤ 10 min (Thessaloniki: ≤ 15 min, `max_headway_s` 900, indicative above 10), 07:00–21:00, at mid-route | `cv_h` = population stddev / mean headway, taken over headways that do not span a collection outage (below); `wait_min` = 0.5·mean·(1 + cv_h²); `ewt_min` = wait − mean/2; `off_headway_share` = share with \|h − mean\| > mean/2 | `headways` |
| Frequency band | every line with ≥ 4 daytime departures | mean scheduled headway 07:00–21:00, bands ≤5, 5–10, 11–15, 16–30, 31–59, 60, >60 min | `frequency` |
| Origin on-time (OTP) | lines with a timetable and a known scheduled departure | on time = departure 1 min early to 5 min late (`early_s`, `late_s`; rt#178); earlier counts as not on time and is reported apart | `origin_otp` |
| Start delay | Athens (OASA daily schedule) | delay of each run at its first stop: mean, p90, histogram | `start_delay` |
| Trips run | Athens, Thessaloniki, citybus | planned trips and how many ran (coverage ≥ 0.5) | `trips` |
| Line reliability | Athens (OASA daily schedule) | trips not seen (`missed`) out of measured planned trips (`planned - unmeasured`) over complete days with a daily schedule and ≤ 25 % network missed; optional time bands by scheduled start (`early`, `am_peak`, `midday`, `pm_peak`, `evening`) | `reliability.json`; day `trips.by_line[].bands`, `validity` |
| Live segment level | Athens, Thessaloniki | median speed of the buses of any line that crossed the stop-to-stop segment in the last 15 min, over the usual speed of the segment (`segspeed`, current slot only, bins weighted by travel time, ≥ 80 % of the metres known) | `/v2/lines/{id}/vehicles` `segments` |
| Live vehicle level | Athens, Thessaloniki | frequent direction: gap to the bus ahead at the last stop passed vs the usual headway there (`usual`); sparse: `delay_s` | `/v2` Vehicle `quality` |

### Athens fix history (#241)

The CSV and public cache key still distinguish each suspension list. The Athens server
records each observed snapshot under `history/.athens-v1/` (one small journal per source
day). Speed, usual passes, trips (including the feed majority), restart and replay can
reuse old rows in either direction only with matching source metadata, shapes, effective
matcher geometry, trip/route identities and spans. Do not infer a pass at a suspended stop.
Unseen versions stay separate; a stamp observed with conflicting identities is excluded.
Keep the journal with the archives. Other cities and histories without this evidence
use exact stamps. A corrupt journal disables aliases without clearing any known stamp
collisions. Offline stats and replay warn and continue with this restricted selection;
degraded replay doesn't use or update its normal usual-day cache.
The single server writer repairs only an incomplete EOF record with no line break
and a valid record prefix. It preserves complete observations, including a complete
object missing just its final newline, and replaces the journal atomically. Invalid
interior records, complete malformed records, and journals over 4 MiB are not
rewritten. Existing stats and usual day files are not rebuilt automatically.

### Live levels (contract rev 23, `internal/quality`)

| Level | Segment: ratio = speed now / usual | Vehicle, frequent: d = \|gap − usual\| / usual | Vehicle, sparse: delay |
|---|---|---|---|
| `normal` | ≥ 0.8 | ≤ 0.25 | −60 to +300 s |
| `worse` | 0.5 to < 0.8 | ≤ 0.5 | +301 to +600 s, or earlier than −60 s (`early`) |
| `much_worse` | < 0.5 | > 0.5 | > +600 s |
| `unknown` | < 2 buses in 15 min, or no usual speed | no gap yet | no `delay_s` |

- Frequent = usual headway (the `usual` store's median gap in the hour) ≤ 10 min at the stop.
  `bunched` = gap < 0.5 × usual. No vehicle level at all while fewer than 3 past days of the day
  type are known.
- A stop pass is the crossing of the stop's metre along the shape, interpolated between two fixes
  at most 600 s apart; the first two stops of a Pattern give no gap (buses wait there, as in
  `usual`). A fix pair faster than 20 m/s (+100 m) is a GPS jump and starts the run over; the same
  bus at the same stop again within 10 min is no pass. Segment traversals are pooled across lines
  by stop pair, when the two stops are as far apart along both shapes (±20 %, the same road): per
  line only 9 % of the segment ratings had 2 buses in 15 min; pooled, 47 % (replay below).
- The gap changes only when a bus passes a stop: a bus stuck between two stops keeps its last level.

Replay of real history (`atrt quality-replay`, Tuesday 2026-10-27, 15 training weekdays, GTFS
2026-07-08):

| Hour | Vehicle fixes: headway basis (normal / worse / much worse / unknown) | schedule basis (normal / worse / much worse) | Segment ratings every 5 min (normal / worse / much worse / unknown) |
|---|---|---|---|
| 08:00 | 1896 / 1176 / 1490 / 2137 (bunched 350) | 9616 / 11004 / 10784 | 51486 / 4789 / 385 / 63140 |
| 18:00 | 261 / 232 / 714 / 426 (bunched 264) | 7718 / 8484 / 11043 | 36755 / 7424 / 735 / 63521 |

The schedule basis is pessimistic in this replay: those days ran on an expired GTFS, and the old
history has no `run_start`, so the delays are against the GTFS and not against OASA's daily
schedule as the server shows them (rev 14). Check the split again on a recent day.

**Collection outages (rt#164 follow-up).** A headway between two consecutive passes is dropped
when the time between them overlaps a run of ≥ 5 minutes in which the city-wide fixes per
minute (all lines of the city, from the day's history rows) are under 30 % of the window's
median minute (`HeadwayOutageShare`, `HeadwayOutageMin`, `internal/stats/headway.go`). It applies
to every city and plan, with no change to the JSON. Thessaloniki 2026-11-13 (outages 13:20–13:50
at 12–30 % of the usual fixes, 14:40–16:10 at about 0): median cv_h 0.99 → 0.46, 19 → 36
directions qualify (the outage headways had pushed their mean over the limit). A normal day
(2026-11-12) is byte-identical. Not done: filtering on the scheduled mean headway, so that missing
passes cannot hide or admit a line (03K/0).

The reference for regularity is the **observed** headway: the scheduled one at mid-route is
not known. So it measures evenness, not whether the promised frequency was kept. Say so when
you cite TCQSM.

## Status per city

| Measure | Athens (OASA) | Thessaloniki (OASTH) | citybus.gr (28 cities) |
|---|---|---|---|
| Headway regularity | **live** (#162, PR #163, from 2026-11-13); shown on the web line card | **live** (#164, PR #166; limit 15 min since #181): GTFS trips, 30 directions qualify on 2026-11-12, none at 10 min | not built: only 2 Patras lines are ≤ 10 min (#165) |
| Frequency band | not built (easy, from the plan) | not built (easy, from GTFS) | **live** (#167, PR #169, merged 2026-11-12): 27 cities |
| Origin OTP | not built; `start_delay` has the data | not checked | **live** (PR #169): 21 cities; shown on the web line card. 2026-11-12: Patras 73.3 %, Larissa 79.8 %, Komotini 92.8 %; the early runs are real, not a bug (see below) |
| Mid-route / terminal OTP, excess wait | planned: needs a pass at every stop | not checked | blocked by #168 (board GPS lag unmeasured) |
| Segment delay (now vs usual) | **live** (#173, contract rev 23): `/v2/lines/{id}/vehicles` `segments` | **live** (#173): same code; not replayed (no history here) | not built: board time lag (#168) |
| Vehicle level (now vs usual) | **live** (#173): `/v2` Vehicle `quality` | **live** (#173): same code | not built: board time lag (#168) |
| Line reliability | **live** from 2026-12-28: backend `stats/v1/reliability.json` and MCP `line_reliability` (#265-#267), web line card (#149) and app line card (#136) read the central file with day-file fallback; day files carry `validity` and `bands` | not built (GTFS-only days, not validated) | not built |

City facts that change what is possible:

- **Athens**: OASA daily schedule archived per day (`internal/server/dailyarchive.go`); GPS for
  buses. Metro and tram have no tracking, only the timetable.
- **Thessaloniki**: no daily schedule; the plan is the GTFS trips (`direction_id` + `shape`),
  switched on by `stats.Plan.GTFSHeadways`.
- **citybus.gr**: a row carries the time the stop board was read, not the GPS time (positions
  ≤ 120 s old; lag unmeasured, #168). The scheduled departure is in the vehicle code
  (`…_17_20`). About 74 % of device-id buses match a run. Most lines run less often than every
  15 min (211 of 226). Drama, Kastoria, Naousa and Skiathos are timetable-only (no live buses).
  Agrinio has no timetable; Veroia has none for Wednesday to Friday.
- **Early departures (checked 2026-11-13, Patras day file 2026-11-12)**: 166 of 791 measured
  runs (21 %) left early. They are real early departures in the data, not a code bug. Evidence:
  - The day file was reproduced exactly from the history (979 runs, 791 measured, 166 early).
  - 945 of 979 codes are a departure of their route in the Thursday timetable. A wrong time zone
    would give ±1 h, not −21 s. No run of the day has an hour ≥ 24.
  - The method cannot make a bus look early: board lag and the 100 m mark both make it look
    late. No first stop of a measured run is more than 100 m along the shape. No code showed two
    buses at once, and no position jumped near a departure.
  - 137 of the 166 left 0–60 s early (median −21 s at metre 100, so about −40 s at the stand).
    In 99, the bus stood at the stand ≥ 1 min first and then left before the minute
    (`pat:…_3031_…_21_00`: stood at metre 1 until 20:59:09, at metre 116 by 20:59:42).
  - 24 left 1–4 min early. 5 left 5–10 min early (601 at 14:00 and 20:45, 609 at 12:04 and
    13:22): the bus drove on with the code of a later slot. They do not change the result.
  - Patras is not special. Early share of measured runs: Ioannina 44 %, Kavala 39 %, Heraklion
    19 %, Volos 17 %, Chios 16 %, Larissa 13 %, Komotini 3 %. Most of them are 0–60 s early.
  - So the 0 to +5 min window (no early slack) sets the share. With −1 min slack Patras would be
    90.6 % instead of 73.3 % (Kavala 97.5 % instead of 60.8 %). Harold chose −1 min on
    2026-11-13 (rt#178, as TCQSM mid-route): day files from 2026-11-13 on use it; older days
    stay 0 to +5 unless rewritten with `--force`.

## Resources (oracle-vm, measured 2026-11-13)

- RAM is the limit: about 348 MB free. Container `atrt-citybus` uses 80 MB of 400 MB; one stats
  pass over all 28 cities peaks at about 90 MB RSS. Stream hourly files (`stats.RunFiltered`);
  never load a whole day per city.
- Disk is not a limit (174 GB free). citybus history is about 11 MB/day, kept 30 days.
  Stats JSON is 2–12 KB per city-day; the #169 blocks add 0.1–5 KB.
- **Athens GPS archive (#264):** `athens-history-archive.timer` on the mini PC copies closed
  hours and `.athens-v1/` from `a1` to `~/transit-archive/athens` nightly, privately and never
  deleting; the server keeps 30 days. Code and install steps: `deploy/history-archive/`.
- History releases (#175): `atrt-history-release.timer` runs on `vps-atrt` since 2026-12-03
  (05:30 and 11:30 Athens). Its first run uploaded 2026-11-12 to 2026-12-02 as
  `history-citybus-2026-11` and `history-citybus-2026-12`. 2026-11-30 lacks the hours
  2026-11-29T22 to 2026-11-30T02 UTC (the move from oracle-vm). Steps: [citybus.md](citybus.md)
  (History releases).
- Live quality (#173), measured on the replay of 2026-10-27 08:00 (48 887 fixes, 1074 buses):
  14.5 µs per fix (the tracker, the usual lookup with its hourly cache, the level), about 0.15 ms
  CPU per second of Athens traffic; rating every segment of every shape takes 2.8 ms. Memory:
  +12.7 MB (35 751 stop passes, 38 322 traversals, the usual rows of the stops looked up in two
  hours). Athens runs in a
  200 MB container (`compose.yaml`); oracle-vm (citybus) gets none of it.
- Day files are written once after the day ends. A changed formula applies to new days only,
  unless old days are rewritten with `--force` (production; ask Harold). For Thessaloniki pass
  `--city thessaloniki` too, or the rewritten days have no `headways` (rt#183).

## What the user sees (web `athens-transit-map`, app `athens-transit-app`)

Today (web, design v3 of 2026-11-13, mockup `athens-transit-map/docs/mockups/quality-v3.html`;
`src/lib/quality.ts`, `src/lib/ui/QualityPill.svelte`, `src/lib/ui/LineCard.svelte`): the line card
shows one neutral pill under its header, only when there is data (no grey pill). It reads yesterday's
day file of the city; until that file is written (mornings, until about 13:00) it reads the day before
and says «Προχθές» instead of «Χθες». Neither file: no pill.

- The level is a 3-bar meter, not a dot: 3 green bars = normal, 2 yellow (`--late1`), 1 red
  (`--late3`); the unlit bars are muted. The words keep `--fg` / `--muted`, for 4.5:1 in light and dark.
- Frequent direction (a `headways` entry for the line and the shown direction; the card's direction
  is matched to the stats `dir` through the line's timetable headsign): `cv_h` ≤ 0.39 three bars,
  ≤ 0.74 two, above one. Text «Χθες · αναμονή ~{wait_min}′ (κανονικά ~{mean/2}′)», to the half
  minute; no brackets at three bars.
- Sparse citybus.gr line (`origin_otp.by_line`, per line, ≥ 5 measured runs): ≥ 80 % three bars,
  70–79 % two, < 70 % one. Text «Χθες · N στα 10 δρομολόγια στην ώρα».
- A tap opens a panel under the pill. Sparse: the day's split at the origin (νωρίτερα / στην ώρα /
  πάνω από 5′ αργά, with counts), the on-time share of the last 7 days with a dashed 80 % line, and
  the note «Στην ώρα: 0 έως 5′ μετά το πρόγραμμα. Όποιο φεύγει νωρίτερα μετράει εκτός, γιατί όποιος
  έρχεται στην ώρα το χάνει.» (To change: since rt#178 on time is 1′ early to 5′ late; the web
  should read `early_s` from the day file.) Frequent: the wait of the last 7 days with a dashed line at the
  even-service wait (mean/2), and the passes and mean headway of the day. The 7 day files load
  only when the panel opens; a day without data is an empty slot.
- Athens and Thessaloniki sparse lines: no pill (no OTP yet). Day files before 2026-11-12 have no
  `wait_min`: no pill for that day.
- The direction control under the pill is always the two-segment control; the header shows the
  line chip and the line name.

The app (`athens-transit-app`, v0.4.0, main 2f50c93) shows the same pill on the line card (`lib/ui/quality_pill.dart`: 3-bar meter, a tap opens the day and the last 7 days), a level ring round each bus of the open line and of the starred lines, and a yellow or red halo on slow parts of the open line (`lib/ui/map_screen.dart`, live levels above). The web stats view (`src/lib/ui/StatsView.svelte`) shows trips run, buses on the road, network speed and slowest/fastest lines.

Line reliability is computed once on the backend (2026-12-28, #265–#267): day files carry
optional `validity` reasons and time `bands`, the `stats` branch has `v1/reliability.json` for
Athens (latest 28 days, weekday/weekend, a part null under 20 measured trips, bands only from
20 measured trips), and the MCP tool `line_reliability` returns the line's period, sample and
the limit «A trip not seen may only have lost its GPS; this is not a cancellation count.»
Web (line card, #149) and app (line card, #136) show it from 2026-12-28.

Agreed design (Harold, 2026-11-13; mockup `athens-transit-map/docs/mockups/quality-v2.html`, refined
by v3 above: neutral copy, level meter instead of words like «Αραιά»;
the first, rejected one is `quality-v1-rejected.html`: too much information, unclear words):

- **Arrival range (Athens, contract rev 28, #269)**: live `GET /v1/stops/{id}` rows of OASA buses
  carry `at_low`/`at_high`, where `half = round(35 + 0.14*eta + 0.35*max(0, age-90))`,
  `at_low = max(now, at-half)` and `at_high = at+half`; only matched buses not waiting at their
  first stop, fix age <= 120 s, eta <= 20 min. A bus waiting at its first stop carries
  `waiting: true` only. Clients show 3–10′ as a range and 11′+ or waiting as `~N′`.
- **One scale, three levels, the same meaning everywhere**: green = normal, yellow = a little
  worse, red = much worse; grey = unknown. Always compared with the **usual** for the same
  hour and day type.
- Plain words, no percentages, no A–F letters, no jargon ("φάλαγγα", "εκτός ρυθμού" rejected).
  Wording: line «Κανονικά / Αραιά (αργεί) / Πολύ αραιά (αργεί πολύ)», vehicle «Στην ώρα του /
  Λίγο πίσω / Πολύ πίσω», segment «Κίνηση κανονική / Πιο αργά από συνήθως / Πολύ αργά».
- **Line** (badge on the line card): starts with **yesterday**, from the daily stats. Frequent
  line: the average wait vs the usual one. Sparse line: share of runs on time.
- **Vehicle** (marker colour, replaces the delay colours over time): frequent line = gap to the
  bus ahead vs the usual headway; sparse line = delay vs the timetable.
- **Segment** (between two stops, on the line's stop strip): speed now vs the usual speed.

Goal (later): show **today against the typical range**, like "usually busy" charts: the usual
band for this hour and where today is now.

## Roadmap

1. ~~Merge PR #169 (citybus frequency + origin OTP)~~ done 2026-11-12; Patras early share checked 2026-11-13: real, not a bug.
2. ~~Web: line badge "χθες" on the line card from the daily stats (Athens, Thessaloniki,
   citybus)~~ done 2026-11-13 (web 1f0fd68).
3. ~~Backend: live "now vs usual" per segment (`segspeed` baseline) and per vehicle (gap to the bus
   ahead on frequent lines).~~ done 2026-11-13 (#173, contract rev 23).
4. Web and app: vehicle and segment colours on the new scale; retire the delay colours.
5. Backend: a pass at every stop → mid-route/terminal OTP, segment delay history, the 608
   inter-stop travel times for the researcher.
6. "Today vs typical" ranges.

Side work: #168 (citybus board GPS lag), #175 (citybus history releases, done 2026-12-03 on vps-atrt).

## How to update

- Change the "Last update" date.
- Update the status table cell of each city and measure you touched, with the issue or PR.
- New measure: add a row to "Measures" with its exact formula and field name.
- New user-facing decision: add it to "What the user sees", with the date and the mockup path.
- Keep it short: this file says what is true now; history lives in git and the issues.
