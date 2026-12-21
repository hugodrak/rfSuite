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
| 3 | **FM** broadcast – stereo, RDS, band scan | 88–108 MHz | working |
| 4 | **ATC** AM airband – 8.33 kHz channels, squelch, scan | 118–137 MHz | working |
| 5 | **DVB-T/T2** – multiplex analyser (mode, GI, P1/TPS) + TS input | UHF 21–48 | working (sim; live validation pending) |
| 6 | **IoT** – ISM sensors via rtl_433, wM-Bus meters | 433 / 868 MHz | groundwork |
| 7 | **CELL** – LTE/5G cell scanner + tower map | 700 / 800 / 900 MHz | working |

Press the module number (`1`–`7`) to switch tabs.

One dongle can only tune one frequency at a time. The module registry
therefore runs at most one SDR module per dongle: starting a module stops
only the module that currently holds the same dongle. With two dongles, ADS-B
can run around the clock on one while other modules use the other (see
[Multiple dongles](#multiple-dongles)).

## Quick start

```sh
brew install librtlsdr          # or: apt install rtl-sdr
brew install rtl_433            # only needed for the IoT module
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
-adsb-device 1|serial:XXXX  which dongle ADS-B uses (same for -ais/-fm/-atc/-iot/-cell-device)
-adsb-record file.avr       append raw frames to a replayable file (also -ais-record)
-ais-source rtlsdr|nmea-udp|nmea-tcp|replay
-fm-source rtltcp|sim       sim = synthetic band, no hardware (same for -atc/-cell-source)
-tv-source rtltcp|sim|ts    DVB-T analyser; ts = MPEG-TS from a DVB-T2 tuner (-tv-ts URL/file)
-fm-freq 99.3               start FM on a station (also -atc-freq 118.505)
-iot-source rtl433|replay|net
-iot-file testdata/iot-sample.jsonl   replay simulated sensors
-update-db                  download the offline aircraft DB and exit
-dev web                    serve web assets from disk (live frontend editing)
```

Override flags (`-listen`, `-<module>-*`) apply to the running instance only and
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

## FM and ATC

Both use `rtl_tcp` plus native Go DSP (`internal/dsp`). Audio plays in the
browser through an AudioWorklet. FM has stereo, RDS (station name, radio text)
and a band scan. ATC uses the 8.33 kHz channel names, has squelch, and can
monitor one channel or scan a list.

## DVB-T / T2

An RTL-SDR cannot decode a DVB-T2 multiplex: 8 MHz needs 9.14 MS/s (the
dongle gives 2.4), and the RTL2832U's demodulator is DVB-T only and needs a
kernel driver. rfSuite instead *measures* every multiplex: a sweep over UHF
21–48 finds the occupied channels, and three 2.29 MHz slices per channel
give the FFT size and guard interval (cyclic prefix), DVB-T2 detection with
its P1 signalling (T2/T2-Lite, SISO/MISO, FFT, mixed frames), DVB-T TPS
(constellation, code rates, hierarchy, cell ID), frequency offset, implied
dongle ppm and SNR/MER. Reference sequences come from ETSI EN 302 755 /
EN 300 744 via GNU Radio's gr-dtv tables. For services and now/next, use a
real DVB-T2 tuner and `-tv-source ts -tv-ts udp://@239.1.1.1:1234` (or an
HDHomeRun `http://<ip>:5004/auto/v<ch>`, tvheadend, or a `.ts` file).

## IoT / ISM sensors (groundwork)

Runs `rtl_433` (433.92 MHz, 868 MHz or hopping) and tracks the devices it hears:
weather stations, thermometers, tyre sensors, remotes, door sensors and meters.
Wireless M-Bus meters (868.95 MHz) are parsed in pure Go (`internal/wmbus`).

Privacy: payloads are decoded and decrypted (AES mode 5) **only for meters you
mark as your own and add a key for**. Other people's meters keep only header
fields: maker, type and ID. Decrypting meters you don't own is not allowed in
Sweden. Meter keys are stored in the config, never logged, and returned as
`********` by the API.

## Cellular (LTE / 5G)

Scans the bands the RTL-SDR v3 can reach (B28 700, B20 800, B8 900 MHz) and
finds cells in Go: LTE PSS/SSS with MIB decode, and the 5G NR SSB on n28. It
shows PCI, signal, SINR and the dongle's ppm error, which you can apply to every
module. A band chart shows the carriers with the operators that hold each band
in Sweden.

The tower map uses the OpenCelliD database (opt-in, free token, downloaded into
`data/`). A PCI can't be linked to a specific OpenCelliD cell, so for a heard
cell the map offers **candidate** towers by operator, technology and distance.
3.5 GHz 5G is out of reach for this dongle.

## Themes

- **Dark**: low-glare tactical palette.
- **Red**: pure red on black, to keep your night vision. Toggle with `T`.

## Offline aircraft data

Run `./bin/rfsuite -update-db` once (or use Settings → Offline Data) to
download the tar1090-db aircraft database (~9 MB) into `data/`. Registration,
type and model are then looked up locally. Airline names come from the
callsign prefix, using a table built into the binary.

## Offline basemap

The map is drawn from vector tile packs embedded in the binary
(`web/data/map/*.rfm.gz`, ~8.3 MB), so it works with no network. Detail follows
the zoom level:

| Pack | Map zoom | Coverage | Content |
|------|----------|----------|---------|
| L4 | ≤ 4 | world | Natural Earth land, large lakes, borders |
| L7 | 5–7 | Europe | OSM coastline (Nordics), lakes, rivers, motorways/major roads, rail, urban areas |
| L10 | 8–10 | Sweden, Finland, Estonia (+ coast) | OSM coastline, lakes, rivers, roads down to secondary, rail, built-up areas |
| L13 | ≥ 11 | Stockholm and eastern Mälaren | OSM, all water, all streets down to residential, rail |

Outside a pack's coverage the map falls back to the next coarser pack.
`web/data/map/places.json` holds the place labels. Rebuild with
`tools/mapbuild` (see the header of `tools/mapbuild/main.go` for the
downloads; `-detail minlon,minlat,maxlon,maxlat` moves the L13 region).

## Online features (off by default)

Settings → *Online* has one master switch plus two sub-toggles:

- **Map tiles**: dark raster basemap. The offline vector basemap is always available.
- **Enrichment**: looks up an aircraft's registration, type and operator by its
  ICAO hex code on hexdb.io. Results are cached on disk in `data/`, so they
  keep working offline afterwards.
- **OpenCelliD**: downloads the Swedish tower database (MCC 240) with your
  free token. The token is stored in the config and never shown or logged.

## Layout

```
cmd/rfsuite/            entry point
internal/core/          module contract, registry (per-device SDR arbitration), SSE
internal/sdr/           dongle enumeration, device specs, bias-tee
internal/config/        persistent settings
internal/server/        HTTP API + static assets
internal/enrich/        optional online lookups + disk cache
internal/dsp/           shared DSP (filters, resampling, FFT, IQ/complex helpers)
internal/acdb/          offline aircraft DB + airline table
internal/ocid/          OpenCelliD tower DB
internal/wmbus/         Wireless M-Bus parser and decryption
internal/mpegts/        MPEG-TS PSI/SI demux (PAT, PMT, SDT, NIT, EIT p/f)
internal/modules/adsb/  decoder, CPR, tracker, sources
internal/modules/ais/   GMSK/HDLC AIS decoder
internal/modules/fm/    WBFM, stereo, RDS
internal/modules/atc/   AM airband
internal/modules/iot/   rtl_433 source, device tracker
internal/modules/cell/  LTE/NR cell search, band scan
internal/modules/tv/    DVB-T/T2 band sweep, CP/P1/TPS analysis, TS input
internal/modules/planned/ roadmap placeholders
web/                    embedded frontend (vanilla ES modules, Leaflet, Blueprint icons)
tools/                  asset/dev helpers
```

## Third-party

- Leaflet (BSD-2)
- Blueprint icons © Palantir (Apache-2.0)
- Basemap: © OpenStreetMap contributors (ODbL 1.0), via Geofabrik extracts and
  osmdata.openstreetmap.de land polygons; Natural Earth (public domain)
- Airports/runways from OurAirports (public domain)
- Airline table from OpenFlights (ODbL)
- Aircraft DB downloaded on demand from tar1090-db (not bundled)
- Tower data from OpenCelliD (CC BY-SA 4.0), downloaded on demand (not bundled)
- rtl_433 (GPL-2.0) is run as an external program, not bundled
- wM-Bus test vectors in `internal/wmbus/wmbus_test.go` come from wmbusmeters (GPL-3.0)
- DVB P1/S1/S2, continual-pilot and TPS carrier tables in `internal/modules/tv/tables.go` are spec constants (ETSI EN 302 755 / EN 300 744) taken from GNU Radio gr-dtv (GPL-3.0)

## License

Apache-2.0, see [LICENSE](LICENSE).
