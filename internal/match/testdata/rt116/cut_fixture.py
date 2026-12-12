"""Cut a small GTFS zip for one day of line 87P out of a full Thessaloniki slice (rt#116).

Usage: python3 -I cut_fixture.py <in.zip> <YYYYMMDD> <out.zip>
Keeps the 87P trips that run on that date and overlap 10:00-15:00, with their stop times,
stops and shapes, and the calendar_dates rows of that date only.
"""
import csv, io, sys, zipfile

src, day, dst = sys.argv[1], sys.argv[2], sys.argv[3]
z = zipfile.ZipFile(src)


def read(name):
    text = z.read(name).decode("utf-8-sig")
    rows = list(csv.reader(io.StringIO(text)))
    return rows[0], rows[1:]


def secs(hms):
    h, m, s = map(int, hms.split(":"))
    return h * 3600 + m * 60 + s


out = {}
rh, routes = read("routes.txt")
routes = [r for r in routes if r[rh.index("route_short_name")] == "87P"]
route_ids = {r[0] for r in routes}
out["routes.txt"] = (rh, routes)

ch, cal = read("calendar_dates.txt")
cal = [r for r in cal if r[1] == day and r[2] == "1"]
services = {r[0] for r in cal}

th, trips = read("trips.txt")
trips = [t for t in trips if t[th.index("route_id")] in route_ids and t[th.index("service_id")] in services]
ids = {t[th.index("trip_id")] for t in trips}

sh, st = read("stop_times.txt")
by_trip = {}
for r in st:
    if r[sh.index("trip_id")] in ids:
        by_trip.setdefault(r[sh.index("trip_id")], []).append(r)
keep = set()
for tid, rows in by_trip.items():
    times = [secs(r[sh.index("arrival_time")]) for r in rows]
    if min(times) <= 15 * 3600 and max(times) >= 10 * 3600:
        keep.add(tid)
trips = [t for t in trips if t[th.index("trip_id")] in keep]
st = [r for tid in sorted(keep) for r in by_trip[tid]]
out["trips.txt"] = (th, trips)
out["stop_times.txt"] = (sh, st)
used_services = {t[th.index("service_id")] for t in trips}
out["calendar_dates.txt"] = (ch, [r for r in cal if r[0] in used_services])
out["calendar.txt"] = (read("calendar.txt")[0], [])

stop_ids = {r[sh.index("stop_id")] for r in st}
sth, stops = read("stops.txt")
out["stops.txt"] = (sth, [s for s in stops if s[sth.index("stop_id")] in stop_ids])

shape_ids = {t[th.index("shape_id")] for t in trips}
shh, shapes = read("shapes.txt")
out["shapes.txt"] = (shh, [s for s in shapes if s[shh.index("shape_id")] in shape_ids])

with zipfile.ZipFile(dst, "w", zipfile.ZIP_DEFLATED) as w:
    for name, (head, rows) in out.items():
        buf = io.StringIO()
        cw = csv.writer(buf, lineterminator="\n")
        cw.writerow(head)
        cw.writerows(rows)
        w.writestr(name, buf.getvalue())
print(dst, len(trips), "trips", len(st), "stop times", len(shape_ids), "shapes")
