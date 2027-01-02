// Hourly live-feed health check for Staseis (Athens, Thessaloniki and citybus.gr cities).
//
// Runs on oracle-vm as the user service transit-health.service (see README.md). It fetches
// /v2/vehicles for Athens/Thessaloniki and the z9 vehicle tiles for citybus cities, evaluates a
// set of anomalies, persists hit/miss counters in state.json, logs one line to health.log and
// sends one ntfy notification when an anomaly becomes new or recovered.
//
// Unit tests: node --test deploy/transit-health/transit-health.test.mjs

import { appendFileSync, mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const config = {
  maxAgeS: 120,
  minSample: 5,
  maxNoPositionRatio: 0.1,
  maxStaleRatio: 0.6,
  maxNoDirectionRatio: 0.2,
  feedOldS: 300,
  serviceHours: [7, 22],
  persistRuns: 2,
  // A number applies every day. {weekday, weekend} lowers the floor on reduced-service days.
  // Greek public holidays are skipped for count-based `empty` checks entirely.
  minVehicles: {
    athens: 100,
    thessaloniki: 30,
    patras: { weekday: 3, weekend: 2 },
    heraklion: { weekday: 3, weekend: 2 },
    larissa: { weekday: 3, weekend: 2 },
    volos: { weekday: 2, weekend: 2 },
    // Ioannina's tiny Saturday fleet is often 0-1 bus; only the weekday floor alerts.
    ioannina: { weekday: 2, weekend: 0 },
  },
  checkDirection: ["athens", "thessaloniki"],
};

const ROWS = [
  ["agrinio", "agq", "Αγρίνιο", "στο Αγρίνιο", [21.415, 38.617], 12, 45, [38.49, 20.87, 38.81, 21.64]],
  ["alexandroupoli", "axd", "Αλεξανδρούπολη", "στην Αλεξανδρούπολη", [25.875, 40.855], 12, 24, [40.81, 25.65, 41.05, 26.08]],
  ["arta", "art", "Άρτα", "στην Άρτα", [20.983, 39.131], 12, 20, [38.99, 20.83, 39.21, 21.12]],
  ["veroia", "ver", "Βέροια", "στη Βέροια", [22.211, 40.538], 13, 14, [40.43, 22.12, 40.64, 22.35]],
  ["volos", "vol", "Βόλος", "στον Βόλο", [22.95, 39.367], 13, 15, [39.27, 22.86, 39.42, 23.09]],
  ["drama", "dra", "Δράμα", "στη Δράμα", [24.143, 41.147], 13, 13, [41.06, 24.04, 41.22, 24.26]],
  ["heraklion", "her", "Ηράκλειο", "στο Ηράκλειο", [25.135, 35.324], 13, 14, [35.21, 25.02, 35.37, 25.24]],
  ["ioannina", "ioa", "Ιωάννινα", "στα Ιωάννινα", [20.847, 39.65], 12, 20, [39.51, 20.69, 39.79, 21]],
  ["kavala", "kva", "Καβάλα", "στην Καβάλα", [24.404, 40.939], 13, 12, [40.89, 24.35, 40.98, 24.47]],
  ["kastoria", "kso", "Καστοριά", "στην Καστοριά", [21.258, 40.512], 13, 16, [40.45, 21.1, 40.6, 21.35]],
  ["katerini", "kat", "Κατερίνη", "στην Κατερίνη", [22.5, 40.27], 12, 17, [40.13, 22.37, 40.37, 22.63]],
  ["corfu", "cfu", "Κέρκυρα", "στην Κέρκυρα", [19.88, 39.614], 13, 16, [39.5, 19.77, 39.74, 19.96]],
  ["kozani", "kzi", "Κοζάνη", "στην Κοζάνη", [21.79, 40.292], 12, 20, [40.14, 21.67, 40.38, 21.94]],
  ["komotini", "kom", "Κομοτηνή", "στην Κομοτηνή", [25.401, 41.116], 12, 18, [40.97, 25.25, 41.21, 25.56]],
  ["lamia", "lam", "Λαμία", "στη Λαμία", [22.432, 38.894], 13, 15, [38.78, 22.32, 38.97, 22.54]],
  ["larissa", "lra", "Λάρισα", "στη Λάρισα", [22.421, 39.631], 13, 22, [39.53, 22.26, 39.8, 22.53]],
  ["mesologgi", "mes", "Μεσολόγγι", "στο Μεσολόγγι", [21.424, 38.394], 12, 24, [38.32, 21.2, 38.53, 21.62]],
  ["mitilini", "mjt", "Μυτιλήνη", "στη Μυτιλήνη", [26.543, 39.103], 12, 20, [38.98, 26.38, 39.21, 26.65]],
  ["naousa", "nao", "Νάουσα", "στη Νάουσα", [22.125, 40.635], 13, 17, [40.57, 21.99, 40.75, 22.28]],
  ["xanthi", "xan", "Ξάνθη", "στην Ξάνθη", [24.898, 41.124], 13, 12, [41.03, 24.82, 41.18, 24.98]],
  ["patras", "pat", "Πάτρα", "στην Πάτρα", [21.741, 38.23], 13, 18, [38.12, 21.6, 38.34, 21.87]],
  ["ptolemaida", "pto", "Πτολεμαΐδα", "στην Πτολεμαΐδα", [21.675, 40.515], 12, 20, [40.42, 21.51, 40.63, 21.88]],
  ["serres", "ser", "Σέρρες", "στις Σέρρες", [23.552, 41.087], 12, 16, [40.96, 23.42, 41.14, 23.68]],
  ["chalkida", "cha", "Χαλκίδα", "στη Χαλκίδα", [23.632, 38.459], 13, 17, [38.33, 23.49, 38.55, 23.73]],
  ["chania", "chq", "Χανιά", "στα Χανιά", [24.029, 35.507], 13, 12, [35.44, 23.92, 35.58, 24.12]],
  ["chios", "jkh", "Χίος", "στη Χίο", [26.132, 38.348], 13, 13, [38.27, 26.05, 38.45, 26.19]],
  ["salamina", "sal", "Σαλαμίνα", "στη Σαλαμίνα", [23.48, 37.958], 13, 14, [37.85, 23.39, 38.03, 23.57]],
  ["skiathos", "jsi", "Σκιάθος", "στη Σκιάθο", [23.455, 39.152], 13, 12, [39.11, 23.37, 39.22, 23.54]],
];

const SERVICE = {
  dra: "timetable",
  pto: "timetable",
  cha: "timetable",
  kso: "timetable",
  nao: "timetable",
  jsi: "timetable",
  ver: "partial",
  ser: "partial",
  kom: "partial",
  kat: "partial",
  agq: "partial",
  mes: "partial",
  jkh: "partial",
  art: "gaps",
};

export const CITYBUS = ROWS.map(([slug, code, name, inName, center, zoom, radiusKm, box]) => ({
  slug, code, name, inName, center, zoom, radiusKm, box, service: SERVICE[code] ?? "live",
}));
const CITYBUS_API = "https://staseis-rt.haroldpoi.dev";

const ATHENS_PARTS = new Intl.DateTimeFormat("en-CA", {
  timeZone: "Europe/Athens",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  hourCycle: "h23",
});

function athensParts(date) {
  const parts = Object.fromEntries(ATHENS_PARTS.formatToParts(date).filter(p => p.type !== "literal").map(p => [p.type, p.value]));
  return { iso: `${parts.year}-${parts.month}-${parts.day}`, hour: Number(parts.hour) };
}

const FIXED_HOLIDAYS = new Set(["01-01", "01-06", "03-25", "05-01", "08-15", "10-28", "12-25", "12-26"]);

function orthodoxEaster(year) {
  // Meeus Julian algorithm; 1900-2099 is 13 days behind the Gregorian calendar.
  const a = year % 4, b = year % 7, c = year % 19;
  const d = (19 * c + 15) % 30;
  const e = (2 * a + 4 * b - d + 34) % 7;
  const month = Math.floor((d + e + 114) / 31);
  const day = ((d + e + 114) % 31) + 1;
  return new Date(Date.UTC(year, month - 1, day) + 13 * 86400000);
}

function isoAddDays(iso, days) {
  const [y, m, d] = iso.split("-").map(Number);
  return new Date(Date.UTC(y, m - 1, d) + days * 86400000).toISOString().slice(0, 10);
}

function easterIso(year) {
  return orthodoxEaster(year).toISOString().slice(0, 10);
}

/** Greek public holidays (fixed and movable relative to Orthodox Easter) for 1900-2099. */
export function isGreekHoliday(iso) {
  const [y, m, d] = iso.split("-").map(Number);
  if (FIXED_HOLIDAYS.has(`${String(m).padStart(2, "0")}-${String(d).padStart(2, "0")}`)) return true;
  const easter = easterIso(y);
  return [-48, -2, 0, 1, 50].some(offset => isoAddDays(easter, offset) === iso);
}

export function inService(hour, cfg = config) {
  const [start, end] = cfg.serviceHours;
  return start <= hour && hour < end;
}

/** Day context in Athens time: hour, date, weekday/weekend/holiday. */
export function dayContext(nowMs, cfg = config) {
  const { iso, hour } = athensParts(new Date(nowMs));
  const weekday = new Date(`${iso}T00:00:00Z`).getUTCDay();
  const holiday = isGreekHoliday(iso);
  const weekend = weekday === 0 || weekday === 6;
  return {
    date: iso,
    hour,
    weekday,
    weekend,
    holiday,
    dayType: holiday ? "holiday" : weekend ? "weekend" : "weekday",
    inService: inService(hour, cfg),
  };
}

export function minVehiclesFor(city, cfg = config, dayType = "weekday") {
  const value = cfg.minVehicles[city];
  if (value === undefined) return undefined;
  if (typeof value === "number") return value;
  return dayType === "weekend" || dayType === "holiday" ? value.weekend : value.weekday;
}

export function fromV2(city, body) {
  const vehicles = (body?.vehicles ?? []).map(v => ({
    hasPosition: v?.position != null,
    at: v?.position != null && typeof v.position.at === "number" ? v.position.at : null,
    direction: v?.direction === undefined ? null : v.direction,
  }));
  return {
    city,
    error: null,
    updatedAt: typeof body?.updated_at === "number" ? body.updated_at : null,
    sources: (body?.sources ?? []).map(s => ({ id: s.id, state: s.state })),
    vehicles,
  };
}

export function fromTiles(city, bodies) {
  const seen = new Set();
  const vehicles = [];
  let updatedAt = null;
  for (const body of bodies) {
    if (typeof body?.updated_at === "number" && (updatedAt === null || body.updated_at > updatedAt)) {
      updatedAt = body.updated_at;
    }
    for (const v of body?.vehicles ?? []) {
      const id = String(v?.id);
      if (seen.has(id)) continue;
      seen.add(id);
      vehicles.push({
        hasPosition: typeof v?.lat === "number" && typeof v?.lon === "number",
        at: typeof v?.position_at === "number" ? v.position_at : null,
        direction: undefined,
      });
    }
  }
  return { city, error: null, updatedAt, sources: [], vehicles };
}

export const lngToX = (lng, z) => Math.floor((lng + 180) / 360 * 2 ** z);
export function latToY(lat, z) {
  const r = lat * Math.PI / 180;
  return Math.floor((1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2 * 2 ** z);
}
export function tilesFor(box, z = 9) {
  const [south, west, north, east] = box;
  const out = [];
  const x0 = lngToX(west, z), x1 = lngToX(east, z);
  const y0 = latToY(north, z), y1 = latToY(south, z);
  for (let x = x0; x <= x1; x++) {
    for (let y = y0; y <= y1; y++) out.push([x, y]);
  }
  return out;
}

const ratio = (k, n) => n === 0 ? 0 : k / n;

/**
 * Evaluate one city sample. `day` is the object returned by dayContext (or a boolean
 * inService for simple callers, treated as a weekday). On Greek public holidays the
 * count-based `empty` check is skipped: reduced fleets are expected then, while HTTP
 * errors, feed staleness, source states, stale positions and missing positions are
 * still checked.
 */
export function evaluateCity(sample, cfg, nowS, day) {
  const inServiceNow = typeof day === "object" ? day.inService : day;
  const dayType = typeof day === "object" ? (day.dayType ?? "weekday") : "weekday";
  if (sample.kind === "readiness") {
    if (sample.error !== null) {
      return {
        city: sample.city,
        count: 0,
        anomalies: inServiceNow ? [{ code: "error", detail: sample.error }] : [],
        checked: ["error"],
      };
    }
    if (!inServiceNow) return { city: sample.city, count: 0, anomalies: [], checked: ["error"] };
    return {
      city: sample.city,
      count: 0,
      anomalies: sample.ready === true ? [] : [{ code: "collector", detail: "collector feed not ready" }],
      checked: ["error", "collector"],
    };
  }
  const count = sample.vehicles.length;
  if (sample.error !== null) {
    return { city: sample.city, count: 0, anomalies: [{ code: "error", detail: sample.error }], checked: ["error"] };
  }
  if (!inServiceNow) {
    return { city: sample.city, count, anomalies: [], checked: ["error"] };
  }
  const anomalies = [];
  const checked = ["error", "empty", "feed_old", "source"];
  const min = minVehiclesFor(sample.city, cfg, dayType);
  if (dayType !== "holiday" && min !== undefined && count < min) {
    anomalies.push({ code: "empty", detail: `${count} vehicles < ${min}` });
  }
  if (sample.updatedAt === null) {
    anomalies.push({ code: "feed_old", detail: "no updated_at" });
  } else if (nowS - sample.updatedAt > cfg.feedOldS) {
    anomalies.push({ code: "feed_old", detail: `updated ${nowS - sample.updatedAt}s ago` });
  }
  const badSources = sample.sources.filter(s => s.state === "stale" || s.state === "down");
  if (badSources.length > 0) {
    anomalies.push({ code: "source", detail: badSources.map(s => `${s.id}=${s.state}`).join(", ") });
  }
  if (count >= cfg.minSample) {
    checked.push("no_position", "no_direction");
    const noPos = sample.vehicles.filter(v => !v.hasPosition).length;
    if (ratio(noPos, count) > cfg.maxNoPositionRatio) {
      anomalies.push({ code: "no_position", detail: `${noPos}/${count} without position` });
    }
    const positioned = sample.vehicles.filter(v => v.hasPosition && v.at !== null);
    if (positioned.length >= cfg.minSample) {
      checked.push("stale");
      const old = positioned.filter(v => nowS - v.at > cfg.maxAgeS).length;
      if (ratio(old, positioned.length) > cfg.maxStaleRatio) {
        anomalies.push({ code: "stale", detail: `${old}/${positioned.length} older than ${cfg.maxAgeS}s` });
      }
    }
    if (cfg.checkDirection.includes(sample.city)) {
      const noDir = sample.vehicles.filter(v => v.direction === null || v.direction === undefined).length;
      if (ratio(noDir, count) > cfg.maxNoDirectionRatio) {
        anomalies.push({ code: "no_direction", detail: `${noDir}/${count} without direction` });
      }
    }
  }
  return { city: sample.city, count, anomalies, checked };
}

export function step(prev, results, persistRuns) {
  const state = {};
  for (const [city, codes] of Object.entries(prev)) {
    state[city] = {};
    for (const [code, st] of Object.entries(codes)) state[city][code] = { ...st };
  }
  const events = [];
  for (const r of results) {
    const city = state[r.city] ??= {};
    const details = new Map(r.anomalies.map(a => [a.code, a.detail]));
    for (const code of r.checked) {
      const st = city[code] ??= { hit: 0, miss: 0, active: false };
      if (details.has(code)) {
        st.hit += 1;
        st.miss = 0;
        if (!st.active && st.hit >= persistRuns) {
          st.active = true;
          events.push({ city: r.city, code, kind: "new", detail: details.get(code) });
        }
      } else {
        st.miss += 1;
        st.hit = 0;
        if (st.active && st.miss >= persistRuns) {
          st.active = false;
          events.push({ city: r.city, code, kind: "recovered" });
        }
      }
    }
  }
  for (const [city, codes] of Object.entries(state)) {
    for (const [code, st] of Object.entries(codes)) {
      if (!st.active && st.hit === 0) delete codes[code];
    }
    if (Object.keys(codes).length === 0) delete state[city];
  }
  return { state, events };
}

export function formatMessage(events) {
  if (events.length === 0) return null;
  const fresh = events.filter(e => e.kind === "new").length;
  const recovered = events.length - fresh;
  const lines = events.map(e => e.kind === "new"
    ? `\uD83D\uDD34 ${e.city} ${e.code}: ${e.detail ?? ""}`
    : `\uD83D\uDFE2 ${e.city} ${e.code} recovered`);
  return { title: `Staseis: ${fresh} new, ${recovered} recovered`, body: lines.join("\n") };
}

export function logLine(iso, day, results, events) {
  const part = kind => {
    const list = events.filter(e => e.kind === kind).map(e => `${e.city}/${e.code}`);
    return list.length === 0 ? "-" : list.join(",");
  };
  const cities = results.map(r => {
    if (r.anomalies.some(a => a.code === "error")) return `${r.city}=error`;
    const codes = r.anomalies.map(a => a.code);
    return codes.length === 0 ? `${r.city}=${r.count}` : `${r.city}=${r.count}!${codes.join("+")}`;
  });
  return `${iso} ${day ? "day" : "night"} ${cities.join(" ")} | new: ${part("new")} | recovered: ${part("recovered")}`;
}

export function targets() {
  return [
    { city: "athens", kind: "v2", url: "https://transit.haroldpoi.dev/v2/vehicles" },
    { city: "thessaloniki", kind: "v2", url: "https://transit-thess.haroldpoi.dev/v2/vehicles" },
    ...CITYBUS.map(c => ({
      city: c.slug,
      kind: "tiles",
      api: CITYBUS_API,
      code: c.code,
      tiles: tilesFor(c.box, 9),
    })),
    // The citybus follower's /readyz fails when its collector stream is stale (no board
    // events for MaxAge=120 s). On holidays empty fleets skip the count check, so this
    // detects a stopped collector or upstream outage while HTTP itself still answers.
    { city: "citybus", kind: "readiness", url: `${CITYBUS_API}/readyz` },
  ];
}

const UA = "staseis-transit-health";
const TIMEOUT_MS = 20000;
const CONCURRENCY = 4;

function args(argv) {
  let dryRun = false;
  let stateDir = process.env.STATE_DIR || join(homedir(), ".local/state/transit-health");
  const simulate = [];
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--dry-run") dryRun = true;
    else if (a === "--state") stateDir = argv[++i] ?? stateDir;
    else if (a === "--simulate") {
      const v = argv[++i] ?? "";
      const cut = v.indexOf(":");
      if (cut > 0) simulate.push({ city: v.slice(0, cut), code: v.slice(cut + 1) });
    }
  }
  if (simulate.length > 0 && !argv.includes("--state")) {
    console.error("--simulate needs --state <scratch dir>");
    process.exit(2);
  }
  return { dryRun, stateDir, simulate };
}

async function getJson(url) {
  try {
    const r = await fetch(url, { signal: AbortSignal.timeout(TIMEOUT_MS), headers: { "user-agent": UA } });
    if (!r.ok) return { error: `HTTP ${r.status}` };
    try {
      return { body: await r.json() };
    } catch {
      return { error: "bad JSON" };
    }
  } catch (e) {
    return { error: e instanceof Error ? e.message : String(e) };
  }
}

const failed = (city, error, kind) => ({
  city,
  ...(kind ? { kind } : {}),
  error,
  updatedAt: null,
  sources: [],
  vehicles: [],
});

async function fetchCity(t) {
  try {
    return await fetchCityOrThrow(t);
  } catch (e) {
    return failed(t.city, `bad body: ${e instanceof Error ? e.message : String(e)}`, t.kind);
  }
}

async function fetchCityOrThrow(t) {
  if (t.kind === "readiness") {
    try {
      const r = await fetch(t.url, {
        signal: AbortSignal.timeout(TIMEOUT_MS),
        headers: { "user-agent": UA },
      });
      let body = null;
      try {
        body = await r.json();
      } catch {}
      if (body && typeof body.ready === "boolean") {
        return {
          city: t.city,
          kind: "readiness",
          error: null,
          ready: body.ready,
          updatedAt: null,
          sources: [],
          vehicles: [],
        };
      }
      return failed(t.city, `HTTP ${r.status}`, "readiness");
    } catch (e) {
      return failed(t.city, e instanceof Error ? e.message : String(e), "readiness");
    }
  }
  if (t.kind === "v2") {
    const r = await getJson(t.url);
    return "error" in r ? failed(t.city, r.error) : fromV2(t.city, r.body);
  }
  const bodies = [];
  for (const [x, y] of t.tiles) {
    const r = await getJson(`${t.api}/${t.code}/v1/vehicles/tiles/9/${x}/${y}`);
    if ("error" in r) return failed(t.city, r.error);
    bodies.push(r.body);
  }
  return fromTiles(t.city, bodies);
}

export async function fetchAll(ts) {
  const out = new Array(ts.length);
  let next = 0;
  await Promise.all(Array.from({ length: Math.min(CONCURRENCY, ts.length) }, async () => {
    while (next < ts.length) {
      const i = next++;
      out[i] = await fetchCity(ts[i]);
    }
  }));
  return out;
}

async function deliver(message, dryRun) {
  if (!message) return 0;
  if (dryRun) {
    console.log(message.title);
    console.log(message.body);
    return 0;
  }
  const topic = process.env.NTFY_TOPIC?.trim();
  if (!topic) {
    console.error("NTFY_TOPIC is not set: ~/.config/transit-health/env (NTFY_TOPIC=...)");
    return 1;
  }
  try {
    const r = await fetch("https://ntfy.sh/", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ topic, title: message.title, message: message.body, priority: 4, tags: ["bus"] }),
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    if (!r.ok) {
      console.error(`ntfy POST failed: HTTP ${r.status}`);
      return 1;
    }
  } catch (e) {
    console.error(`ntfy POST failed: ${e instanceof Error ? e.message : String(e)}`);
    return 1;
  }
  return 0;
}

async function main() {
  const { dryRun, stateDir, simulate } = args(process.argv.slice(2));
  mkdirSync(stateDir, { recursive: true, mode: 448 });
  const stateFile = `${stateDir}/state.json`;
  let prev = {};
  try {
    prev = JSON.parse(readFileSync(stateFile, "utf8"));
  } catch {}
  const nowMs = Date.now();
  const nowS = Math.floor(nowMs / 1000);
  const iso = new Date(nowMs).toISOString().replace(/\.\d{3}Z$/, "Z");
  const day = dayContext(nowMs, config);
  const samples = await fetchAll(targets());
  const results = samples.map(s => evaluateCity(s, config, nowS, day));
  for (const sim of simulate) {
    const r = results.find(x => x.city === sim.city);
    if (!r) continue;
    r.anomalies.push({ code: sim.code, detail: "simulated" });
    if (!r.checked.includes(sim.code)) r.checked.push(sim.code);
  }
  const { state, events } = step(prev, results, config.persistRuns);
  const line = logLine(iso, day.inService, results, events);
  appendFileSync(`${stateDir}/health.log`, `${line}\n`);
  console.log(line);
  const code = await deliver(formatMessage(events), dryRun);
  if (code === 0) {
    writeFileSync(`${stateFile}.tmp`, JSON.stringify(state), { mode: 384 });
    renameSync(`${stateFile}.tmp`, stateFile);
  }
  return code;
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href;
if (isMain) process.exitCode = await main();
