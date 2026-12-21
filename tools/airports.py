#!/usr/bin/env python3
"""Build compact offline airport/runway data for the web map from OurAirports.

Input: airports.csv and runways.csv from
https://davidmegginson.github.io/ourairports-data/ (public domain). The CSVs
are treated as untrusted data: only parsed with the csv module, every field is
validated/clamped, nothing is executed.

Selection:
  - Nordic countries (SE, NO, DK, FI, AX by default): every open airport,
    including small airfields, heliports and seaplane bases.
  - Worldwide: large and medium airports.
Runways are kept for the Nordic set plus worldwide large/medium airports, and
only when they are open. Runways without end coordinates get approximate ends
synthesised from the airport position, the true heading (or the runway
designator) and the length, and are flagged as approximate.

Output (written compact, arrays instead of objects to keep the files small):
  airports.json {"v":1,"src":..,"cols":[...],"rows":[[ident,iata,name,type,lat,lon,elev_ft], ...]}
      type: L large, M medium, S small, H heliport, W seaplane base
  runways.json  {"v":1,"src":..,"cols":[...],"rows":[[apt_ident,le,he,lat1,lon1,lat2,lon2,len_ft,width_ft,surface,flags], ...]}
      flags: bit0 lighted, bit1 approximate ends

Usage:
  python3 -I tools/airports.py <airports.csv> <runways.csv> <out-dir> [CC,CC,...]
"""
import csv
import json
import math
import os
import re
import sys

NORDIC_DEFAULT = "SE,NO,DK,FI,AX"
TYPE_CODE = {"large_airport": "L", "medium_airport": "M", "small_airport": "S",
             "heliport": "H", "seaplane_base": "W"}
SRC = "OurAirports (public domain), ourairports.com"
IDENT_RE = re.compile(r"^[A-Z0-9-]{2,10}$")
IATA_RE = re.compile(r"^[A-Z0-9]{3}$")
RWY_RE = re.compile(r"^[A-Z0-9/ -]{1,8}$")

SURFACES = [  # (regex, short code) - first match wins
    (r"ASP|BIT|TAR|MAC|PEM|BLACKTOP", "ASPH"),
    (r"CON|PAV|CEM", "CONC"),
    (r"WAT", "WATER"),
    (r"COM", "COMP"),
    (r"^UNK", ""),
    (r"GRV|GVL|GRE|GRAV|CRUSH|ROCK|COR", "GRAVEL"),
    (r"GRS|GRASS|TURF|SOD", "GRASS"),
    (r"SNOW|ICE", "SNOW/ICE"),
    (r"DIRT|EARTH|SOIL|CLA|LAT|SAND|GND|GROUND", "DIRT"),
]
SURFACES = [(re.compile(r), c) for r, c in SURFACES]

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
    return s[:n]


def surface(s):
    s = clean_text(s, 40).upper()
    if not s:
        return ""
    for rx, code in SURFACES:
        if rx.search(s):
            return code
    return re.sub(r"[^A-Z0-9/ -]", "", s)[:10]


def dest(lat, lon, brg, dist_m):
    r = 6371008.8
    d, t = dist_m / r, math.radians(brg)
    p1, l1 = math.radians(lat), math.radians(lon)
    p2 = math.asin(math.sin(p1) * math.cos(d) + math.cos(p1) * math.sin(d) * math.cos(t))
    l2 = l1 + math.atan2(math.sin(t) * math.sin(d) * math.cos(p1), math.cos(d) - math.sin(p1) * math.sin(p2))
    return math.degrees(p2), (math.degrees(l2) + 540) % 360 - 180


def main(apt_csv, rwy_csv, out_dir, nordic):
    nordic = {c.strip().upper() for c in nordic.split(",") if c.strip()}
    airports, by_ident = [], {}
    with open(apt_csv, newline="", encoding="utf-8") as f:
        for row in csv.DictReader(f):
            t = TYPE_CODE.get(row.get("type", ""))
            if not t:
                continue  # closed, balloonport, unknown
            cc = (row.get("iso_country") or "").upper()
            if not (cc in nordic or t in "LM"):
                continue
            ident = clean_text(row.get("icao_code") or row.get("gps_code") or row.get("ident"), 10).upper()
            if not IDENT_RE.match(ident):
                ident = clean_text(row.get("ident"), 10).upper()
                if not IDENT_RE.match(ident):
                    continue
            lat = num(row.get("latitude_deg"), -90, 90)
            lon = num(row.get("longitude_deg"), -180, 180)
            if lat is None or lon is None:
                continue
            iata = clean_text(row.get("iata_code"), 3).upper()
            if not IATA_RE.match(iata):
                iata = ""
            elev = num(row.get("elevation_ft"), -1500, 30000)
            name = clean_text(row.get("name"), 60)
            rec = [ident, iata, name, t, round(lat, 4), round(lon, 4), None if elev is None else int(round(elev))]
            key = clean_text(row.get("ident"), 10).upper()
            airports.append(rec)
            by_ident[key] = (rec, cc)

    # de-duplicate display idents (rare: two rows mapping to the same code)
    seen, uniq = set(), []
    order = {"L": 0, "M": 1, "S": 2, "W": 3, "H": 4}
    airports.sort(key=lambda a: (order[a[3]], a[0]))
    for a in airports:
        if a[0] in seen:
            continue
        seen.add(a[0])
        uniq.append(a)
    airports = uniq

    runways = []
    with open(rwy_csv, newline="", encoding="utf-8") as f:
        for row in csv.DictReader(f):
            hit = by_ident.get(clean_text(row.get("airport_ident"), 10).upper())
            if not hit:
                continue
            apt, cc = hit
            if apt[3] == "H" or row.get("closed") == "1":
                continue
            le = clean_text(row.get("le_ident"), 8).upper()
            he = clean_text(row.get("he_ident"), 8).upper()
            if le.startswith("H") or not RWY_RE.match(le or "X"):
                continue  # helipads
            if he and not RWY_RE.match(he):
                he = ""
            length = num(row.get("length_ft"), 50, 30000)
            width = num(row.get("width_ft"), 5, 1000)
            lat1, lon1 = num(row.get("le_latitude_deg"), -90, 90), num(row.get("le_longitude_deg"), -180, 180)
            lat2, lon2 = num(row.get("he_latitude_deg"), -90, 90), num(row.get("he_longitude_deg"), -180, 180)
            flags = 1 if row.get("lighted") == "1" else 0
            if None in (lat1, lon1, lat2, lon2):
                hdg = num(row.get("le_heading_degT"), 0, 360)
                if hdg is None:
                    m = re.match(r"^(\d{1,2})", le)
                    if m and 1 <= int(m.group(1)) <= 36:
                        hdg = int(m.group(1)) * 10.0  # magnetic, close enough for a sketch
                if hdg is None or length is None:
                    continue
                half = length * 0.3048 / 2
                lat1, lon1 = dest(apt[4], apt[5], hdg + 180, half)
                lat2, lon2 = dest(apt[4], apt[5], hdg, half)
                flags |= 2
            # sanity: ends must be near each other and near the airport
            if abs(lat1 - lat2) > 0.2 or abs(lon1 - lon2) > 0.4 or abs(lat1 - apt[4]) > 0.3:
                continue
            runways.append([apt[0], le, he, round(lat1, 5), round(lon1, 5), round(lat2, 5), round(lon2, 5),
                            None if length is None else int(length), None if width is None else int(width),
                            surface(row.get("surface")), flags])
    runways.sort(key=lambda r: (r[0], r[1]))

    os.makedirs(out_dir, exist_ok=True)
    dump = lambda obj: json.dumps(obj, ensure_ascii=False, separators=(",", ":"))
    apt_out = {"v": 1, "src": SRC, "nordic": sorted(nordic),
               "cols": ["ident", "iata", "name", "type", "lat", "lon", "elev_ft"], "rows": airports}
    rwy_out = {"v": 1, "src": SRC,
               "cols": ["apt", "le", "he", "lat1", "lon1", "lat2", "lon2", "len_ft", "width_ft", "surface", "flags"],
               "rows": runways}
    for name, obj in (("airports.json", apt_out), ("runways.json", rwy_out)):
        p = os.path.join(out_dir, name)
        with open(p, "w", encoding="utf-8") as f:
            f.write(dump(obj) + "\n")
        print(f"wrote {p}: {len(obj['rows'])} rows, {os.path.getsize(p) / 1024:.0f} KiB")
    counts = {}
    for a in airports:
        counts[a[3]] = counts.get(a[3], 0) + 1
    print("airport types:", counts)


if __name__ == "__main__":
    if len(sys.argv) < 4:
        sys.exit(__doc__)
    main(sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4] if len(sys.argv) > 4 else NORDIC_DEFAULT)
