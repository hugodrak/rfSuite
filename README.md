# rfSuite

Offline-first software-defined-radio suite for an **RTL-SDR v3**, with a fast,
tactical web UI. A single Go binary serves the backend and the embedded frontend.
It needs no internet connection, and nothing leaves the machine unless you turn
on the online features yourself.

## Modules

| # | Module | Band | Status |
|---|--------|------|--------|
| 1 | **ADS-B** – aircraft (Mode S / 1090ES) | 1090 MHz | working |
| 2 | **AIS** – vessels | 161.975 / 162.025 MHz | working (native decoder; live validation pending) |
| 3 | **FM** broadcast + RDS | 88–108 MHz | planned |
| 4 | **ATC** AM airband | 118–137 MHz | planned |
| 5 | **DVB-T/T2** Swedish TV | UHF | planned |

One dongle can only tune one frequency at a time. The module registry
therefore runs at most one SDR module per dongle: starting a module stops
only the module that currently holds the same dongle. With two dongles, ADS-B
can run around the clock on one while other modules use the other (see
[Multiple dongles](#multiple-dongles)).

## Quick start

```sh
brew install librtlsdr          # or: apt install rtl-sdr
go build -o bin/rfsuite ./cmd/rfsuite
./bin/rfsuite                   # http://127.0.0.1:8090
```

Useful flags:

```
-config rfsuite.json        settings file (created on first run)
-listen 0.0.0.0:8090        expose on the LAN
-adsb-source rtl_adsb|avr|beast|replay
-adsb-addr host:30002       for avr (dump1090/readsb raw) or beast (:30005)
-adsb-file file.avr         replay a capture (no hardware needed)
-adsb-device 1|serial:XXXX  which dongle ADS-B uses
-dev web                    serve web assets from disk (live frontend editing)
```

Override flags (`-listen`, `-adsb-*`) apply to the running instance only and
are never written to the config file, not even when you save settings in the
UI. If you change an overridden setting in the UI, that new value is saved
and replaces the override.

## Multiple dongles

Each SDR module has a `device` setting: a device index (`"0"`, `"1"`, ...) or
`"serial:XXXX"`. Indices depend on USB enumeration order, so serials are the
stable choice. `GET /api/devices` lists the attached dongles (index, name,
serial, and which module is using each one).

All stock RTL-SDRs ship with the serial `00000001`, so two dongles can't be
told apart until you give them unique serials. Plug in **one** dongle at a
time and program it with librtlsdr's EEPROM tool, then replug it:

```sh
rtl_test                          # shows the index and serial of each dongle
rtl_eeprom -d 0 -s 00001090       # e.g. 00001090 for the ADS-B dongle
```

Then set e.g. `"adsb": {"device": "serial:00001090"}`. Older configs with a
numeric `"device": 0` still load.

## Bias-tee (RTL-SDR Blog v3)

`"adsb": {"bias_tee": true}` powers an LNA over the coax (4.5 V). It is
**off by default**. Only turn it on if a bias-tee powered LNA or filter is
connected. When a tool supports `-T` (rtl_adsb), it is passed `-T`.
Otherwise (the Homebrew/osmocom `rtl_sdr` has no `-T`) rfSuite runs
`rtl_biast -d <index> -b 1` before it starts rtl_sdr. When the module stops,
it runs `rtl_biast -d <index> -b 0`. In librtlsdr 2.0.x, opening or closing
the device doesn't change the bias-tee state. Tools with a `-T` option do
switch it off when started without `-T`.

## ADS-B sources

- `rtl_adsb`: starts librtlsdr's `rtl_adsb` and decodes its output in Go.
- `avr` / `beast`: connects to an existing `dump1090`/`readsb` feed.
- `replay`: loops an AVR text file. Use it for development and demos.

The Mode S decoder is written in pure Go and covers:

- CRC-24 with single-bit error correction
- DF0/4/5/11/16/17/18/20/21
- callsign, altitude (25 ft and Gillham), squawk, velocity, and emergency status
- global and local CPR position decoding

## Themes

- **Dark**: low-glare tactical palette.
- **Red**: pure red on black, to keep your night vision. Toggle with `T`.

## Offline aircraft data

Run `./bin/rfsuite -update-db` once (or use Settings → Offline Data) to
download the tar1090-db aircraft database (~9 MB) into `data/`. Registration,
type and model are then looked up locally. Airline names come from the
callsign prefix, using a table built into the binary.

## Online features (off by default)

Settings → *Online* has one master switch plus two sub-toggles:

- **Map tiles**: dark raster basemap. The offline vector basemap is always available.
- **Enrichment**: looks up an aircraft's registration, type and operator by its
  ICAO hex code on hexdb.io. Results are cached on disk in `data/`, so they
  keep working offline afterwards.

## Layout

```
cmd/rfsuite/            entry point
internal/core/          module contract, registry (per-device SDR arbitration), SSE
internal/sdr/           dongle enumeration, device specs, bias-tee
internal/config/        persistent settings
internal/server/        HTTP API + static assets
internal/enrich/        optional online lookups + disk cache
internal/modules/adsb/  decoder, CPR, tracker, sources
internal/modules/planned/ roadmap placeholders
web/                    embedded frontend (vanilla ES modules, Leaflet, Blueprint icons)
tools/                  asset/dev helpers
```

## Third-party

- Leaflet (BSD-2)
- Blueprint icons © Palantir (Apache-2.0)
- Natural Earth map data (public domain)
- Airports/runways from OurAirports (public domain)
- Airline table from OpenFlights (ODbL)
- Aircraft DB downloaded on demand from tar1090-db (not bundled)
