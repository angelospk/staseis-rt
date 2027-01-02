import test from "node:test";
import assert from "node:assert/strict";
import {
  config,
  dayContext,
  evaluateCity,
  formatMessage,
  fromTiles,
  fromV2,
  isGreekHoliday,
  logLine,
  minVehiclesFor,
  step,
  tilesFor,
} from "./transit-health.mjs";

const NOW = 1_800_000_000;

function sample(city, count, overrides = {}) {
  const vehicles = Array.from({ length: count }, (_, i) => ({
    hasPosition: true,
    at: NOW - 10,
    direction: 0,
    ...(overrides.vehicle ?? {}),
  }));
  return {
    city,
    error: null,
    updatedAt: NOW - 5,
    sources: [],
    vehicles,
    ...overrides,
    ...(overrides.vehicles ? { vehicles: overrides.vehicles } : {}),
  };
}

const day = (dayType, inService = true) => ({ dayType, inService });

test("Greek public holidays include fixed and Orthodox movable dates for 2027", () => {
  for (const iso of [
    "2027-01-01", "2027-01-06", "2027-03-15", "2027-03-25",
    "2027-04-30", "2027-05-01", "2027-05-02", "2027-05-03",
    "2027-06-21", "2027-08-15", "2027-10-28", "2027-12-25", "2027-12-26",
  ]) {
    assert.equal(isGreekHoliday(iso), true, iso);
  }
  for (const iso of ["2027-01-02", "2027-03-16", "2027-05-04", "2027-06-22", "2027-12-24"]) {
    assert.equal(isGreekHoliday(iso), false, iso);
  }
});

test("dayContext uses Athens local date, hour, weekend and holiday", () => {
  const saturday = dayContext(Date.UTC(2027, 0, 2, 15, 0, 0), config);
  assert.deepEqual(
    { date: saturday.date, hour: saturday.hour, weekday: saturday.weekday, weekend: saturday.weekend, holiday: saturday.holiday, dayType: saturday.dayType, inService: saturday.inService },
    { date: "2027-01-02", hour: 17, weekday: 6, weekend: true, holiday: false, dayType: "weekend", inService: true },
  );
  const lateUtc = dayContext(Date.UTC(2027, 0, 2, 22, 30, 0), config);
  assert.equal(lateUtc.date, "2027-01-03");
  assert.equal(lateUtc.weekday, 0);
  assert.equal(lateUtc.dayType, "weekend");
  assert.equal(lateUtc.inService, false);
  const newYear = dayContext(Date.UTC(2027, 0, 1, 10, 0, 0), config);
  assert.equal(newYear.date, "2027-01-01");
  assert.equal(newYear.holiday, true);
  assert.equal(newYear.dayType, "holiday");
  assert.equal(newYear.inService, true);
  const monday = dayContext(Date.UTC(2027, 0, 4, 8, 0, 0), config);
  assert.equal(monday.dayType, "weekday");
  assert.equal(monday.inService, true);
});

test("weekend thresholds avoid Ioannina 1-vehicle false empty; weekday 2 floor still applies", () => {
  assert.equal(minVehiclesFor("ioannina", config, "weekday"), 2);
  assert.equal(minVehiclesFor("ioannina", config, "weekend"), 1);
  assert.equal(minVehiclesFor("athens", config, "weekend"), 100);
  assert.equal(minVehiclesFor("arta", config, "weekend"), undefined);

  const one = evaluateCity(sample("ioannina", 1), config, NOW, day("weekend"));
  assert.deepEqual(one.anomalies, []);
  assert.ok(one.checked.includes("empty"));

  const zero = evaluateCity(sample("ioannina", 0), config, NOW, day("weekend"));
  assert.deepEqual(zero.anomalies.map(a => [a.code, a.detail]), [["empty", "0 vehicles < 1"]]);

  const weekdayOne = evaluateCity(sample("ioannina", 1), config, NOW, day("weekday"));
  assert.deepEqual(weekdayOne.anomalies.map(a => [a.code, a.detail]), [["empty", "1 vehicles < 2"]]);
});

test("Greek holidays skip only the count-based empty check, keeping errors/staleness/source checks", () => {
  // 2027-01-01 12:02 Athens: Heraklion had 1 vehicle (< 3 weekday floor) on New Year's Day.
  const her = evaluateCity(sample("heraklion", 1), config, NOW, day("holiday"));
  assert.deepEqual(her.anomalies, []);
  assert.ok(her.checked.includes("empty"));

  const vol = evaluateCity(sample("volos", 0), config, NOW, day("holiday"));
  assert.deepEqual(vol.anomalies, []);

  const oldFeed = evaluateCity(sample("volos", 0, { updatedAt: NOW - 1000 }), config, NOW, day("holiday"));
  assert.deepEqual(oldFeed.anomalies.map(a => a.code), ["feed_old"]);

  const downSource = evaluateCity(
    sample("athens", 200, { sources: [{ id: "oasa", state: "down" }] }),
    config, NOW, day("holiday"),
  );
  assert.deepEqual(downSource.anomalies.map(a => a.code), ["source"]);

  const error = evaluateCity({ city: "her", error: "HTTP 502", updatedAt: null, sources: [], vehicles: [] }, config, NOW, day("holiday"));
  assert.deepEqual(error.anomalies.map(a => a.code), ["error"]);
});

test("readiness probe catches collector outage on holidays while count checks still skip", () => {
  const ready = evaluateCity(
    { city: "citybus", kind: "readiness", error: null, ready: true, updatedAt: null, sources: [], vehicles: [] },
    config, NOW, day("holiday"),
  );
  assert.deepEqual(ready.anomalies, []);
  assert.ok(ready.checked.includes("collector"));

  const down = evaluateCity(
    { city: "citybus", kind: "readiness", error: null, ready: false, updatedAt: null, sources: [], vehicles: [] },
    config, NOW, day("holiday"),
  );
  assert.deepEqual(down.anomalies.map(a => [a.code, a.detail]), [["collector", "collector feed not ready"]]);

  const night = evaluateCity(
    { city: "citybus", kind: "readiness", error: null, ready: false, updatedAt: null, sources: [], vehicles: [] },
    config, NOW, day("holiday", false),
  );
  assert.deepEqual(night.anomalies, []);

  const httpError = evaluateCity(
    { city: "citybus", kind: "readiness", error: "HTTP 502", ready: undefined, updatedAt: null, sources: [], vehicles: [] },
    config, NOW, day("holiday"),
  );
  assert.deepEqual(httpError.anomalies.map(a => a.code), ["error"]);
});

test("weekend thresholds still catch real emptiness for the larger fleets", () => {
  const her = evaluateCity(sample("heraklion", 1), config, NOW, day("weekend"));
  assert.deepEqual(her.anomalies.map(a => [a.code, a.detail]), [["empty", "1 vehicles < 2"]]);
  const larissa = evaluateCity(sample("larissa", 0), config, NOW, day("weekend"));
  assert.deepEqual(larissa.anomalies.map(a => [a.code, a.detail]), [["empty", "0 vehicles < 2"]]);
  const patras = evaluateCity(sample("patras", 1), config, NOW, day("weekend"));
  assert.deepEqual(patras.anomalies.map(a => [a.code, a.detail]), [["empty", "1 vehicles < 2"]]);
  const volos = evaluateCity(sample("volos", 1), config, NOW, day("weekend"));
  assert.deepEqual(volos.anomalies.map(a => [a.code, a.detail]), [["empty", "1 vehicles < 2"]]);
});

test("position and stale checks remain active when the sample is large enough", () => {
  const five = Array.from({ length: 5 }, () => ({ hasPosition: true, at: NOW - 999, direction: null }));
  const stale = evaluateCity(sample("athens", 5, { vehicles: five }), config, NOW, day("weekday"));
  assert.ok(stale.anomalies.some(a => a.code === "stale"));
  const noPos = evaluateCity(
    sample("athens", 5, { vehicles: Array.from({ length: 5 }, () => ({ hasPosition: false, at: null, direction: null })) }),
    config, NOW, day("weekday"),
  );
  assert.ok(noPos.anomalies.some(a => a.code === "no_position"));
});

test("step persists two-run hysteresis and emits new/recovered events once", () => {
  const bad = evaluateCity(sample("volos", 0), config, NOW, day("weekday"));
  const good = evaluateCity(sample("volos", 2), config, NOW, day("weekday"));

  let r = step({}, [bad], config.persistRuns);
  assert.deepEqual(r.events, []);
  assert.equal(r.state.volos.empty.hit, 1);
  r = step(r.state, [bad], config.persistRuns);
  assert.deepEqual(r.events, [{ city: "volos", code: "empty", kind: "new", detail: "0 vehicles < 2" }]);
  assert.equal(r.state.volos.empty.active, true);
  r = step(r.state, [bad], config.persistRuns);
  assert.deepEqual(r.events, []);
  r = step(r.state, [good], config.persistRuns);
  assert.deepEqual(r.events, []);
  r = step(r.state, [good], config.persistRuns);
  assert.deepEqual(r.events, [{ city: "volos", code: "empty", kind: "recovered" }]);
  assert.deepEqual(r.state, {});
});

test("formatMessage matches the Notify title/body shape", () => {
  assert.equal(formatMessage([]), null);
  const newMsg = formatMessage([{ city: "heraklion", code: "empty", kind: "new", detail: "1 vehicles < 3" }]);
  assert.equal(newMsg.title, "Staseis: 1 new, 0 recovered");
  assert.equal(newMsg.body, "🔴 heraklion empty: 1 vehicles < 3");
  const recMsg = formatMessage([{ city: "ioannina", code: "empty", kind: "recovered" }]);
  assert.equal(recMsg.title, "Staseis: 0 new, 1 recovered");
  assert.equal(recMsg.body, "🟢 ioannina empty recovered");
});

test("fromTiles deduplicates vehicles and takes the newest updated_at", () => {
  const s = fromTiles("volos", [
    { updated_at: 100, vehicles: [{ id: "a", lat: 39.36, lon: 22.95, position_at: 80 }] },
    { updated_at: 120, vehicles: [{ id: "a", lat: 39.37, lon: 22.96, position_at: 110 }, { id: "b", lon: 22.94 }] },
  ]);
  assert.equal(s.updatedAt, 120);
  assert.equal(s.vehicles.length, 2);
  assert.deepEqual(s.vehicles[0], { hasPosition: true, at: 80, direction: undefined });
  assert.deepEqual(s.vehicles[1], { hasPosition: false, at: null, direction: undefined });
});

test("fromV2 maps positions, sources and direction", () => {
  const s = fromV2("athens", {
    updated_at: 500,
    sources: [{ id: "oasa", state: "ok" }, { id: "stasyonline", state: "stale" }],
    vehicles: [{ position: { at: 490 }, direction: 0 }, { position: null }],
  });
  assert.equal(s.updatedAt, 500);
  assert.deepEqual(s.sources, [{ id: "oasa", state: "ok" }, { id: "stasyonline", state: "stale" }]);
  assert.deepEqual(s.vehicles, [
    { hasPosition: true, at: 490, direction: 0 },
    { hasPosition: false, at: null, direction: null },
  ]);
});

test("tilesFor covers the Ioannina box deterministically", () => {
  const tiles = tilesFor([39.51, 20.69, 39.79, 21], 9);
  assert.ok(tiles.length >= 1 && tiles.length <= 9);
  assert.deepEqual(tiles, tilesFor([39.51, 20.69, 39.79, 21], 9));
  for (const [x, y] of tiles) {
    assert.ok(Number.isInteger(x) && Number.isInteger(y));
    assert.ok(x >= 0 && x < 512 && y >= 0 && y < 512);
  }
});

test("logLine reports day/night, counters and anomalies", () => {
  const res = [
    { city: "volos", count: 0, anomalies: [{ code: "empty", detail: "0 vehicles < 2" }], checked: [] },
    { city: "heraklion", count: 1, anomalies: [], checked: [] },
  ];
  const line = logLine("2027-01-02T06:02:32Z", true, res, [{ city: "volos", code: "empty", kind: "new", detail: "0 vehicles < 2" }]);
  assert.equal(line, "2027-01-02T06:02:32Z day volos=0!empty heraklion=1 | new: volos/empty | recovered: -");
});
