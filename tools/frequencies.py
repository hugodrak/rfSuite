#!/usr/bin/env python3
"""Build the offline ATC frequency list (web/data/frequencies.json) from
OurAirports airport-frequencies.csv + airports.csv (public domain,
https://davidmegginson.github.io/ourairports-data/).

The CSVs are treated as untrusted data: parsed with the csv module only, every
field is validated/clamped, nothing is executed.

Selection: every airport in the given countries (SE, NO, DK, FI, AX by
default) that has at least one frequency, open or not closed. Frequencies are
kept exactly as written in the source: in Europe these are 8.33 kHz channel
names (e.g. 118.505 = 118.500 MHz true), which the UI converts.

Output (compact, grouped by airport to stay small):
  {"v":1, "src":.., "countries":[..],
   "cols":["ident","name","cc","lat","lon","freqs"], "fcols":["type","desc","mhz"],
   "rows":[[ident, name, cc, lat, lon, [[type, desc, "118.505"], ...]], ...]}

Usage:
  python3 -I tools/frequencies.py <airport-frequencies.csv> <airports.csv> <out.json> [CC,CC,...]
"""
import csv
import json
import math
import os
import re
import sys

NORDIC_DEFAULT = "SE,NO,DK,FI,AX"
SRC = "OurAirports (public domain), ourairports.com"
IDENT_RE = re.compile(r"^[A-Z0-9-]{2,10}$")
TYPE_RE = re.compile(r"[^A-Z0-9/_ -]")
MHZ_RE = re.compile(r"^\d{1,4}(\.\d{1,4})?$")

csv.field_size_limit(1 << 16)


def num(s, lo, hi):
    try:
        v = float(s)
    except (TypeError, ValueError):
        return None
    if not math.isfinite(v) or v < lo or v > hi:
        return None
    return v


def clean_text(s, n):
    s = "".join(ch for ch in (s or "") if ch.isprintable()).strip()
    return " ".join(s.split())[:n]


def main(freq_csv, apt_csv, out, countries):
    countries = {c.strip().upper() for c in countries.split(",") if c.strip()}
    apts = {}  # OurAirports ident -> [display ident, name, cc, lat, lon, freqs]
    with open(apt_csv, newline="", encoding="utf-8") as f:
        for row in csv.DictReader(f):
            cc = (row.get("iso_country") or "").upper()
            if cc not in countries or row.get("type") == "closed":
                continue
            key = clean_text(row.get("ident"), 10).upper()
            ident = clean_text(row.get("icao_code") or row.get("gps_code") or key, 10).upper()
            if not IDENT_RE.match(ident):
                ident = key
            if not IDENT_RE.match(ident):
                continue
            lat = num(row.get("latitude_deg"), -90, 90)
            lon = num(row.get("longitude_deg"), -180, 180)
            if lat is None or lon is None:
                continue
            apts[key] = [ident, clean_text(row.get("name"), 60), cc, round(lat, 4), round(lon, 4), []]

    n = 0
    with open(freq_csv, newline="", encoding="utf-8") as f:
        for row in csv.DictReader(f):
            a = apts.get(clean_text(row.get("airport_ident"), 10).upper())
            if not a:
                continue
            mhz = clean_text(row.get("frequency_mhz"), 10)
            v = num(mhz, 2, 3000) if MHZ_RE.match(mhz) else None
            if v is None:
                continue
            typ = TYPE_RE.sub("", clean_text(row.get("type"), 12).upper())
            desc = clean_text(row.get("description"), 48)
            rec = [typ, desc, mhz]
            if rec not in a[5]:
                a[5].append(rec)
                n += 1

    rows = [a for a in apts.values() if a[5]]
    for a in rows:
        a[5].sort(key=lambda r: (r[0], float(r[2])))
    rows.sort(key=lambda a: a[0])
    obj = {"v": 1, "src": SRC, "countries": sorted(countries),
           "cols": ["ident", "name", "cc", "lat", "lon", "freqs"], "fcols": ["type", "desc", "mhz"], "rows": rows}
    os.makedirs(os.path.dirname(out) or ".", exist_ok=True)
    with open(out, "w", encoding="utf-8") as f:
        f.write(json.dumps(obj, ensure_ascii=False, separators=(",", ":")) + "\n")
    types = {}
    for a in rows:
        for r in a[5]:
            types[r[0]] = types.get(r[0], 0) + 1
    print(f"wrote {out}: {len(rows)} airports, {n} frequencies, {os.path.getsize(out) / 1024:.1f} KiB")
    print("types:", dict(sorted(types.items(), key=lambda kv: -kv[1])))


if __name__ == "__main__":
    if len(sys.argv) < 4:
        sys.exit(__doc__)
    main(sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4] if len(sys.argv) > 4 else NORDIC_DEFAULT)
