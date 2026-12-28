# Short turns on the 10 highest-rate Athens lines (1–26 Dec 2026)

Issue: #268. Scope: forensic audit only. No code, UI, stats day files, API, issue or PR was
changed; nothing here is published. The companion CSV is
[2026-12-28-short-turns.csv](2026-12-28-short-turns.csv) (200 traced cases, 20 per line).

## Verdict

**The current `short_turn / bus runs` rate is not publishable for any of the 10 lines.** Of 200
sample events, 152 (76%) are matcher/measurement artifacts, 40 (20%) are circular-line loop
completions, 7 (3.5%) are scheduled variants, and only 1 (0.5%) is a candidate real mid-route
turnback (with a GPS/trip-switch caveat). The high rates (especially 560 58.8%, 862 50.7%,
307 48.8%) are mostly `cutRun` treating a normal end-of-run fix gap or a matcher direction switch
as a cut.

Opus low's list was verified but it is the **top 10 by absolute `short_turn` count**, not by rate:
my rates for those 10 lines match its approximations (855 .31, 909 .24, 20 .26, 402 .28, 509 .23,
862 .51, 307 .49, 560 .59, 863 .21, 046 .28). Ranking by rate gives a different top 10 below.

## Inputs and method

- **Archive:** `/home/harold/transit-archive/athens/` (720 closed hourly `*.csv.gz` for
  2026-11-28..2026-12-28 UTC plus `.athens-v1` journal). Local days are Europe/Athens (UTC+2 in
  December), so day `YYYY-MM-DD` reads archive hours from `D-1T21` through `D+1T00` UTC, matching
  `stats.Inputs` (30 min before start, 3 h after end, plus `TripSlack` = 30 min).
- **Stats day files:** downloaded from
  `https://raw.githubusercontent.com/angelospk/staseis-rt/stats/v1/index.json` and
  `.../days/2026-12-01.json`..`days/2026-12-26.json` into `/tmp` for inspection. All ranking
  numbers come from these files.
- **Code rules read:** `internal/stats/trips.go` (`cutRun`, `cut`, `fix`, `endRun`) and
  `internal/stats/cuts_test.go`, plus `internal/server/dailyarchive.go` / `starts.go`
  (`shapesOf`, `endMatches`, `lineShapes`, `DailyPlan`). Exact run/cut semantics:
  `CutLow=0.1`, `CutHigh=0.9`, `RunBack=0.5`, `TripSlack=30 min`, `VanishGap=15 min`. A run is a
  vehicle's fixes on one line/direction key and continues while `t - r.last < TripSlack` (30 min,
  not 15) and not `back`; `back` is `share < r.at-RunBack`, or for a shape-span change on the same
  key `metres < r.m-RunBack*max(span lengths)`. Any row of the vehicle — matched or not, any line
  — calls `fix()` and sets `r.after` to the first time after `r.last`; it does not close the run.
  `endRun` requires `fixes >= 2`, `r.at >= CutLow`, `r.hi < CutHigh`, and `r.first` inside the
  day, then sets `heard = r.after` when nonzero, else the next matched fix time (0 if none):
  `heard == 0 || heard-r.last >= VanishGap` counts `vanished`; otherwise `short_turn` only if
  `turned` (same line and another direction key, or `back`). `docs/QUALITY.md` reviewed for
  current wording/roadmap.
- **Shape/stop geometry for tracing:** feed snapshot from the rolling release
  `gtfs-snapshot/manifest.json` + `snapshot.bin` (`2026-11-18-closed-400507`; 111,556 trips,
  704 shapes, 8,322 stops), decoded with the repo's `internal/gtfs` / `internal/stats.SpanOf`.
  Archive rows from 1–9 Dec carry the older `2026-07-08` feed stamp; their trip IDs mostly differ
  from the current snapshot, so their spans were mapped through `shape_id` when the shape still
  exists. Three old shapes are absent from the current snapshot (`126:5333`, `837:3582`,
  `837:4526`) and their spans were bounded from observed `s_m`; this affects only part of 1–9 Dec
  classification, not the ranking (which uses the day files).
- **Valid days:** 23 of the 26 days: exclude 2026-12-08 (no trips; feed switch), 2026-12-16
  (missed 35% > 25%), 2026-12-25 (missed 30% > 25%). Formula used for the rate:
  `sum(short_turn) / (sum(run) + sum(partial))` over valid days, lines with ≥ 100 measured runs.
- **Detector validation:** a Python port of `cutRun` over archive rows (including all rows of the
  tracked vehicles found in every line, since `fix()`/`cut()` are per vehicle, not per line)
  used these exact semantics: 30 min continuation (`SLACK=1800` s), `fix()` updating `after` from
  any row before version/trip filters, the share/metres `back` rule across variant spans, and
  `heard = r.after` else next matched fix in `endRun`. No classifications changed after this
  check. It reproduced the day-file `short_turn`/`vanished` counts within 0–2 events per line-day
  and undercounted 33 of 2,819 valid-day short turns (1.2%); this residual is from other-line
  rows assumed to have valid cut keys and from the three missing old-feed shapes/spans, not from
  the run/cut semantics above. Ranking uses the authoritative day files, not the port.
- **Sampling:** deterministic `random.Random(268)`; 20 events per line (200 total), stratified by
  `turn_share_of_route` bins (`<0.5`, `0.5–0.7`, `0.7–0.85`, `0.85–<0.9`), with forced inclusion
  of rare variant-shape events for 805 (shape 3849), 819 (shape 5150) and 503 (shape 4273).
  Each sampled event was traced from the vehicle's archive fixes: run start/fixes, last matched
  fix, next matched fix on the same line, all rows between (matched or not, including other
  lines), coordinates, route shape projection, distance/advance along the last shape, gap and
  nearest stop. CSV columns beyond the required ones record the shapes, `s_m`, next fix time,
  gap, advance along the last shape, last stop and a free-text note.
- **Verdict definitions used in the CSV:**
  - `matcher`: measurement/assignment artifact — either a **terminal boundary** (last matched
    fix < 90% because no fix arrived in the final segment, next matched fix on the opposite
    direction at/after the terminal: normal run completion), a **direction switch** (next matched
    fix lies ahead along the same route shape, but the matcher re-assigned it to the overlapping
    opposite-direction shape), or the 817 plan/direction-assignment defect below. Two
    inconclusive cases are kept under `matcher` and labelled `matcher (inconclusive)` in the CSV.
  - `loop`: circular line (`126`, `837`; both marked `Circular`, one daily direction) — run
    completes the loop and the next matched fix is on the same shape at the next lap; unmatched
    rows often show the remaining loop.
  - `scheduled_variant`: run on a scheduled alternate/short shape (805 `3849`, 819 `5150`,
    503 `4273`) that legitimately ends at that variant's terminal; it is still counted because
    the last matched fix is below `CutHigh` for that shape.
  - `real`: a mid-route physical reversal before any terminal: next fix is behind along the last
    shape by > 300 m, and the last fix is not in the final 25% of the route.

## Ranking: top 10 by rate (valid days, 1–26 Dec)

| Rank | Line | short_turn | run | partial | run+partial | Rate | vanished | planned | valid days with line | Sample verdicts (20 each) |
|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---|
| 1 | 560 | 416 | 667 | 41 | 708 | **0.588** (58.8%) | 27 | 779 | 23 | 20 matcher (20 terminal) |
| 2 | 862 | 440 | 786 | 82 | 868 | **0.507** (50.7%) | 20 | 987 | 23 | 20 matcher (19 terminal, 1 inconclusive) |
| 3 | 307 | 439 | 833 | 67 | 900 | **0.488** (48.8%) | 32 | 1055 | 23 | 20 matcher (13 terminal, 6 direction switch, 1 inconclusive) |
| 4 | Β15 | 79 | 161 | 7 | 168 | **0.470** (47.0%) | 8 | 224 | 18 | 19 matcher (terminal), 1 real candidate |
| 5 | 126 | 354 | 652 | 119 | 771 | **0.459** (45.9%) | 14 | 819 | 23 | 20 loop |
| 6 | 805 | 182 | 402 | 13 | 415 | **0.439** (43.9%) | 6 | 517 | 23 | 18 matcher (terminal), 2 scheduled_variant |
| 7 | 819 | 185 | 436 | 13 | 449 | **0.412** (41.2%) | 14 | 495 | 23 | 18 matcher (17 terminal, 1 direction switch), 2 scheduled_variant |
| 8 | 837 | 293 | 665 | 49 | 714 | **0.410** (41.0%) | 29 | 861 | 23 | 20 loop |
| 9 | 817 | 259 | 678 | 89 | 767 | **0.338** (33.8%) | 24 | 1706 | 23 | 20 matcher (plan/direction defect) |
| 10 | 503 | 172 | 478 | 42 | 520 | **0.331** (33.1%) | 12 | 618 | 23 | 17 matcher (14 terminal, 3 direction switch), 3 scheduled_variant |

Lines just below: 164 .328, 855 .308, 402 .282, 046 .276, 825 .268, 881 .260, 20 .258, 026 .255.
Opus low's lines ranked by absolute count and their rates: 855 543 st (.308), 909 499 (.240),
20 482 (.258), 402 481 (.282), 509 467 (.235), 862 440 (.507), 307 439 (.488), 560 416 (.588),
863 364 (.208), 046 355 (.276). Seven of the rate top-10 lines (Β15, 126, 805, 819, 837, 817,
503) were absent from Opus's count-ranked list; only 560, 862 and 307 overlap.

`valid days with line` is the number of the 23 valid days on which the line appears in
`trips.by_line` (including days with `planned > 0` and 0 measured runs). It is 23 for every top
line except Β15 (18): Β15 is absent from the day file on 5 valid days (12, 13, 19, 20 and 26 Dec)
and has planned 16 / run 0 on 5–6 Dec; its totals (planned 224, short_turn 79) are across the 18
present line-days.

## Cause breakdown (200 sampled events)

| Cause | n | Share | Notes |
|---|---:|---:|---|
| matcher — terminal boundary | 120 | 60.0% | Last matched fix at 70–89% of route, no fix in final 1–3 km, next fix on opposite direction after terminal. |
| matcher — direction switch | 10 | 5.0% | Next fix projects 1–4.5 km **ahead** on the same route shape, but was matched to the overlapping opposite shape (307 6×, 503 3×, 819 1×). |
| matcher — 817 plan/direction assignment | 20 | 10.0% | Shape 3041 `ΜΑΝΔΡΑ- ΕΛΥΣΙΝΑ` matches both directions, is unmeasured into `dailyOf=-1`; runs on shape 5716 end below `CutHigh` and next matched fix is on 3041. |
| matcher — inconclusive (kept under matcher) | 2 | 1.0% | 862 2026-12-24 veh 93849; 307 2026-12-26 veh 98910 (`s_m` jump/GPS inconsistency); CSV notes say `matcher (inconclusive)`. |
| loop | 40 | 20.0% | 126 and 837 circular lines (same-shape new lap; unmatched rows continue around loop). |
| scheduled_variant | 7 | 3.5% | 805 shape 3849 (2), 819 shape 5150 (2), 503 shape 4273 (3). |
| real | 1 | 0.5% | Β15 2026-12-07 veh 71438, 40% outbound, next fix 1.5 km behind on opposite shape; single 295 s gap, GPS jump not fully excluded. |
| **Total** | **200** | **100%** | |

## Representative traced cases

| Line | Date | Vehicle | Start | Turn | Share | Last shape → next shape | Next stop | Advance along last shape | Verdict / evidence |
|---|---|---|---|---|---:|---|---|---:|---|
| 560 | 2026-12-01 | 10163 | 06:25:35 | 06:35:27 | 0.826 | 1829 → 1830 | Ν. ΕΡΥΘΡΑΙΑ | +930 m | matcher, terminal boundary: last fix 4196 m (83%), next fix at opposite terminal sm 0 after 300 s. |
| 862 | 2026-12-02 | 93810 | 19:53:11 | 20:06:16 | 0.809 | 2146 → 2150 | ΑΝΩ ΕΛΕΥΣΙΝΑ | +1159 m | matcher, terminal boundary: last fix sm 4772 (span 107–5871), next at opposite start sm 0 after 456 s. |
| 307 | 2026-12-15 | 98910 | 18:02:58 | 18:34:00 | 0.396 | 2513 → 3984 | ΘΑΛΕΙΑΣ | +2387 m | matcher, direction switch: next coordinate projects 2.4 km ahead on 2513 (off 2 m) but matcher put it on opposite shape 3984 at sm 15805. |
| Β15 | 2026-12-07 | 71438 | 07:03:02 | 07:13:50 | 0.397 | 2979 → 2204 | ΘΕΡΜΟΠΥΛΩΝ | −1539 m | `real` candidate: outbound to 3015/7542 m then opposite shape 2204 at 5748/7333 (1.5 km behind), 295 s gap; no terminal at last fix. |
| 126 | 2026-12-03 | 59789 | 15:16:28 | 15:58:28 | 0.511 | 5332 → 5332 | 7η ΑΓ. ΒΑΡΒΑΡΑΣ | −9043 m | loop: 23 fixes around circular route to sm 9186/17986; 11 unmatched fixes 16:00–16:30 complete loop; next matched at sm 143 on next lap. |
| 805 | 2026-12-09 | 93845 | 05:00:06 | 05:05:21 | 0.741 | 3849 → 4935 | 2η ΤΖΑΒΕΡΔΕΛΛΑ | +911 m | scheduled_variant: short shape 3849 (Αγ.Σωτήρας→Νεοκτίστα, 5.1 km) ends at its own terminal; next fix on 4935. |
| 819 | 2026-12-13 | 32149 | 15:38:51 | 15:50:48 | 0.877 | 5150 → 4000 | ΠΡΩΤΕΩΣ | −308 m | scheduled_variant: Sunday alternative shape 5150 completes route; next fix on 4000. |
| 837 | 2026-12-07 | 30901 | 16:38:32 | 17:03:23 | 0.585 | 3582 → 3582 | ΘΕΜΙΣΤΟΚΛΕΟΥΣ | n/a (old shape) | loop: circular line; next matched fix same shape sm 740 after 923 s; 2 unmatched rows between. |
| 817 | 2026-12-19 | 98968 | 21:21:41 | 22:05:22 | 0.657 | 5716 → 3041 | ΔΕΗ | −1959 m | matcher, plan/direction: 3041 is excluded from cut (~38 unmeasured runs/day); next matched fix on 3041. |
| 503 | 2026-12-10 | 98974 | 17:20:12 | 17:25:04 | 0.151 | 2188 → 4470 | ΓΕΦΥΡΑ | +4457 m | matcher, direction switch: next coordinate projects 4.5 km ahead on 2188 (off 2 m), matched to opposite shape 4470 at sm 5265. |

## Main findings per suspicious line (560 / 862 / 307)

- **560 (58.8%, 20/20 matcher, all terminal boundary):** every sampled event is a bus finishing
  its normal run at Ν. Ερυθραία / Στ. Κηφισιά. The last matched fix is typically 0.6–1.9 km and
  3–10 min before the opposite-direction start; no unmatched fixes exist in between, i.e. the
  bus simply had no GPS fix in the final segment and the next fix started the return trip.
  `cutRun` sees `hi < 0.9` and calls it a short turn. No real operational turn was found.
- **862 (50.7%, 20/20 matcher):** same terminal-boundary pattern at Παραλία / Ανώ Ελευσίνα
  (19/20; next fix at or just past the opposite terminal, 5–11 min gap, run reaches the terminal
  when projected onto its own shape). One event (2026-12-24, veh 93849, share 0.21, two fixes
  with `s_m` 2020→1676 then next on opposite shape near the terminal) is inconclusive between a
  very short out-and-back near the terminal, GPS jitter and a matcher trip switch; it is kept
  under `matcher` and labelled `matcher (inconclusive)` in the CSV note. Nothing supports the
  51% rate as real cuts.
- **307 (48.8%, 20/20 matcher):** two artifacts. 13/20 are the same terminal-boundary gap at
  Κορωπί / Πλακεντίας. 6/20 have low shares (0.16–0.66) because the bus continued forward along
  its route (2513/5069) but the next fix was matched to the overlapping opposite-direction shape
  (3984/5071) — next coordinates project 1.2–7.6 km **ahead** along the last shape, often with
  offset 0–20 m, including the Γλυκά Νέρα shared corridor. One event (2026-12-26, veh 98910)
  has an inconsistent 5.3 km `s_m` jump and unmatched fixes that project backwards/ahead
  around the shared corridor; kept under `matcher` and labelled `matcher (inconclusive)` in the
  CSV note, not a confirmed turn.

Other line-specific findings:

- **126, 837:** circular lines (`Circular` daily schedule, one direction). Runs complete the
  loop and restart on the same shape; 40/40 sampled events are loop artifacts. 837 also uses
  temporary/market variant shapes (`5824` to Ομόνοια, `6028`, `6031`), all circular-shaped;
  old shape `3582` (1–9 Dec) has no geometry in the current snapshot.
- **817:** shape `3041` has headsign `ΜΑΝΔΡΑ- ΕΛΥΣΙΝΑ` (no spaces around the hyphen). In
  `endMatches`, the end-of-headsign token contains both terminus names, so 3041 matches both
  daily directions; its trips get `dailyOf = -1` and the direction is unmeasurable. Day files
  over the 23 valid days report planned 1,706, run 678, partial 89, unmeasured 880 (~38/day;
  41/79 on 2026-12-10) and short_turn 259. Those 259 are short_turn events on shape 5716 (5716 is
  a shape ID, not a count) whose
  last matched fix is below `CutHigh`; rows on the excluded shape 3041 still update `r.after`
  through `fix()` but do not close the run through `cut()`, so the next 5716 lap closes the old
  run as turned (`back` at the start) and counts it as `short_turn` when `r.after` is under
  15 min later.
- **805, 819, 503:** mostly terminal-boundary gaps, plus scheduled variants (805 short shape
  3849; 819 Sunday alternative 5150; 503 Monday-market 4273). 503 also has 3/20 direction-switch
  events on the shared opposite-direction road; 307-like pattern.

### Existing tests vs the production path

- **Loops:** `TestNoCutOnALoopLine` exists, but its test run reaches 3900/4000 m (97.5% >=
  `CutHigh`) before the next lap starts at 30 m, so `hi >= CutHigh` rejects the cut. Production
  loop runs (126/837) often have their last matched fix below `CutHigh` (0.51–0.89), unmatched
  rows continue around the loop, and the next matched fix is the next lap at ~0 on the same
  shape; `back`/turned is then true and the run is counted. The existing loop test does not
  cover a loop whose last matched fix is below `CutHigh` (no `Circular` awareness in `cutRun`).
- **Variants:** `TestNoShortTurnWhenTheVariantChangesLength` exists, but it covers two
  same-direction shapes of different lengths while the bus **continues forward** (the metres
  comparison stops a false `back`). Production scheduled variants (805 `3849`, 819 `5150`,
  503 `4273`) end at their own terminus below `CutHigh`, and the next matched fix is the
  **opposite-direction** trip, so the direction key changes and `turned` is true. The existing
  variant test does not cover a variant shape finishing below `CutHigh` followed by an opposite
  direction start.

## One recommendation per line

| Line | Recommendation |
|---|---|
| 560 | **Do not publish the short-turn rate.** Fix `cutRun`/endpoint logic first (recognise normal terminal completion when the next fix is at/after the opposite terminal or the last fix is near the end and followed by an opposite-direction start; require a mid-route turn, not a <90% fix gap), then re-audit. |
| 862 | **Do not publish the short-turn rate.** Same terminal-boundary fix and matcher trip-switch check; also compare old (2026-07-08) vs current shape geometry for 1–9 Dec traces. |
| 307 | **Do not publish the short-turn rate.** Fix the matcher so a bus cannot switch to the opposite direction on the shared corridor while continuing forward (keep direction/trip identity across overlapping shapes; verify against next-fix projection); then apply the terminal-boundary cut fix. |
| Β15 | **Do not publish yet.** Apply the terminal-boundary fix (19/20 are normal terminal completions); the single 1/20 candidate (2026-12-07 veh 71438, 40% outbound, 1.5 km reversal) needs a separate check of neighbouring fixes/other days before any real rate is claimed. |
| 126 | **Do not publish; exclude circular lines from short-turn stats.** Keep `TestNoCutOnALoopLine`, but add the missing production case: a loop run whose last matched fix is below `CutHigh` (< 90%) followed by the next lap at 0 on the same shape (e.g. 51% then unseen loop closure then sm 0); guard loop restarts (pass `Circular`/loop identity to `cutRun` or require a mid-route turn) rather than relying on `hi >= CutHigh`. |
| 805 | **Do not publish; exclude scheduled short-working shape 3849 from cuts.** Keep `TestNoShortTurnWhenTheVariantChangesLength`, but add the missing case: variant shape 3849 ends at its own terminus below `CutHigh` and the next matched fix starts opposite direction 4935 (`key` changes → `turned`); apply the terminal-boundary fix to the run's own shape end for 4603/4935 as well. |
| 819 | **Do not publish; exclude scheduled alternate shape 5150 from cuts.** Add the missing variant-terminus → opposite-direction case to the existing length-change test; apply the terminal-boundary fix to 4000/4023 and the matcher direction-switch guard for shared roads. |
| 837 | **Do not publish; exclude circular lines from short-turn stats.** Keep the loop test and add the below-`CutHigh` loop-restart case for 837's circular/variant shapes (6019/6028/6031/5824); also load/keep old shape geometry (3582/4526) if archived days are ever re-scored. |
| 817 | **Do not publish; fix direction/shape matching first.** Correct `endMatches` / headsign parsing (or map shapes by geometry/endpoints) so `3041` (`ΜΑΝΔΡΑ- ΕΛΥΣΙΝΑ`) maps only to the Come/ΕΛΥΣΙΝΑ direction and is measured; add a no-space-hyphen headsign regression test; then rerun the cut detector after the terminal-boundary fix. |
| 503 | **Do not publish; exclude scheduled Monday variant shape 4273 from cuts and fix the matcher direction-switch + terminal-boundary rules.** Keep the length-change test, add the variant-terminus → opposite-direction case, and require an actual mid-route reversal for the 3/20 low-share events (e.g. 2026-12-10 veh 98974 continues forward while re-matched to opposite shape 4470). |

## What should NOT be published yet

- No short-turn percentage, count or ranking on web, app, stats screens, line cards,
  reliability.json, API/MCP responses or push/alerts for any line. In particular, do not
  publish 560 58.8%, 862 50.7%, 307 48.8% or any of the top-10 table as a line quality number.
- Do not fold `short_turn` into the reliability or arrival-range work, and do not show a
  "short turns" badge to riders. Keep the existing day-file fields internal/debug-only.
- Do not claim an "after fix" rate from this sample: 200 cases establish causes, not a corrected
  per-line rate (only 1 real candidate, 2 inconclusive cases kept under matcher, and old-feed
  geometry gaps 1–9 Dec). Recompute the full archive with a fixed matcher/cut rule before any
  publication.

## Caveats and reproducibility

- Ranking numbers are exact from the 26 stats day files at the URL above using the stated valid
  day set and formula; Opus's approximations match to rounding but its list is count-ranked.
- Traces use the archive and the current GTFS snapshot for shape/stop/span projection. For
  1–9 Dec rows stamped `2026-07-08`, the old feed is not in the current snapshot; shape IDs were
  used as a fallback and three old shapes (`126:5333`, `837:3582`, `837:4526`) have approximate
  observed spans. That affects exact `turn_share_of_route` on some old-feed rows and the old
  shape projection for 837, not the classification pattern.
- Two events are kept under `matcher` and labelled `matcher (inconclusive)` in the CSV notes
  (862 2026-12-24 veh 93849; 307 2026-12-26 veh 98910); one `real` case (Β15 2026-12-07
  veh 71438) has only one gap between fixes. All three should be rechecked if the archive is
  re-audited with a fixed matcher.
