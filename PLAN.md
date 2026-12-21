# rfSuite – Implementation Plan

## Principles
- **Offline first.** All core functionality works with no network. Online
  features are opt-in behind a master switch and cache their results to disk.
- **One binary.** Go backend with the frontend embedded and zero external Go
  dependencies. The only external tools are the librtlsdr CLIs and, optionally,
  readsb/dump1090/AIS-catcher/rtl_433.
- **Modular.** Each receiver feature implements `core.Module`
  (`Info/Start/Stop/Mount`) and exposes its API under `/api/<id>/` plus a 1 Hz
  SSE stream. The registry arbitrates dongles: one module per device at a time.
- **Fast and simple UI.** No build step. Vanilla ES modules, a canvas map, and
  in-place DOM updates. Two themes: dark and red (night vision).

## Status
- Phase 1 (ADS-B) core is done and running on the RTL-SDR v3.
- **Now:** Phase 7 Cellular done (live: 7 LTE + 1 NR cell) and Phase 6 IoT groundwork done (live: 1 thermometer, 1 wM-Bus meter). Phase 4 (ATC) is built and committed; its live validation is pending. AIS is built; live validation is waiting for a location with ship reception (first live test 2026-12-13 indoors with a 1090 MHz-length antenna: 0 frames, clean noise).
- Items marked _UPCOMING_ are queued and not started.

## Phase 1 – ADS-B core (done)
- [x] Mode S decoder (CRC, 1-bit fix, CPR, altitude, squawk, velocity) + tests
- [x] Tracker: CPR pairing, plausibility filter, trails, expiry, ICAO→country, mil ranges
- [x] Sources: rtl_adsb, AVR TCP, Beast TCP, replay
- [x] HTTP/SSE API, config persistence, module registry with SDR arbitration
- [x] Optional hexdb.io enrichment with disk cache (off by default)
- [x] Native Go IQ demodulator from `rtl_sdr` (better sensitivity than rtl_adsb)
- [x] Synthetic replay data + recorder for field captures
- [x] Web UI: offline vector map, aircraft layer, table, details, trails,
      range rings, settings, themes, Blueprint icons
- [x] Receiver quality stats: tuned freq, sample rate, gain, tuner, signal/noise
      (dBFS), strong-signal %, msg rates (valid/fixed/rejected), aircraft
      now/unique, max range + polar coverage plot, 60-min history sparklines
- [x] Offline aircraft DB (tar1090-db, downloaded once) + embedded airline table

## Phase 1b – ADS-B polish + hardware (done)
- [x] Offline airports/runways layer (OurAirports, embedded, filtered)
- [x] Bias-tee support (power a filtered 1090 MHz LNA from the v3), off by default
- [x] Multi-dongle support: select devices by index/serial, arbitrate per
      device, so ADS-B can run around the clock on dongle #1 while other
      modules use dongle #2
- [x] Fixes: CLI overrides shouldn't persist into the config file; block
      browser geolocation while online is off; detail-card tooltip flicker;
      scale bar in NM/ft for aviation units; remove `window.rf` debug handle

## Phase 2 – AIS (built; live validation pending)
- [x] Native decoder, NMEA sources, tracker, API, vessel UI, synthetic data
- [ ] Live validation on the dongle (HDLC bit/FCS order against real ships)
- Native Go decoder: 161.975 / 162.025 MHz, GMSK 9600 bd, HDLC/NRZI, CRC.
  Optional fallback: integrate `AIS-catcher`/`rtl_ais` NMEA output.
- NMEA AIVDM parser (msg 1/2/3/5/18/19/21/24), vessel tracker, ship layer on the
  shared map, MMSI→flag offline table (MID), receiver stats like ADS-B.

## Phase 3 – FM broadcast (done)
- [x] rtl_tcp-based tuner (instant retune, gain control), shared by future AM/scanner modules
- [x] Native Go WBFM: MPX, stereo (19 kHz pilot PLL), 50 µs de-emphasis, 48 kHz audio streamed to the browser
- [x] RDS: PI, PS, RadioText, PTY, CT clock, AF, TP/TA, block error rate
- [x] Spectrum/waterfall, band scan with RDS names, station list, presets
- [x] Radio-style UI (no map): frequency display, tuning, meters, RDS panel, spectrum, presets

## Phase 4 – ATC AM airband (built; live validation pending)
- [x] AM demod (8.33/25 kHz channels), AGC, voice band-pass, auto/manual squelch
- [x] Modes: single channel, multi-channel monitor within the tuner window, scanner
- [x] Channel presets from OurAirports frequencies (offline): ESSA, ESSB, Stockholm ACC, guard 121.5
- [x] Activity log of transmissions; optional recording (off by default)
- [x] Full-page ATC UI: channel grid with activity lights, scanner controls, log, spectrum, audio
- [ ] Live validation: tune auto-gain ceiling and squelch offsets against FM intermod on real hardware

## Phase 5 – Swedish DVB-T/T2 _(UPCOMING)_
- The RTL2832U can't decode DVB-T2. Plan: a spectrum/multiplex scanner
  showing Teracom muxes per transmitter. Full DVB-T reception would need
  an external decoder.

## Phase 6 – ISM / IoT sensors _(groundwork done; better antennas, mode 7/ELL decryption, LoRa next)_
- 433.92 MHz and 868 MHz: integrate `rtl_433` JSON output first (weather
  stations, temperature sensors, tyre-pressure sensors, remotes, some meters).
- Wireless M-Bus (EN 13757-4, T1/C1 at 868.95 MHz) for water/heat meters.
  Headers (manufacturer, ID, type, RSSI) are always shown; payload decryption
  only with a user-supplied key for the user's own meter.
- LoRa/LoRaWAN (EU868): show activity in the waterfall, plus header decode
  (DevAddr, FCnt) if feasible. Payloads are encrypted.
- Live device list (type, ID, last seen, RSSI), graphs for your own sensors.
- Legal: Swedish law (LEK) prohibits using or spreading message content not
  meant for you. Log device presence; decrypt only your own devices.

## Phase 7 – Cellular LTE/5G scanner (done; NR PBCH decode and NR CFO mismatch open)
- Hardware limit: the RTL-SDR v3 reaches ~1.7 GHz. Visible downlinks in Sweden:
  700 MHz (B28/n28, LTE + 5G NR), 800 MHz (B20, LTE) and 900 MHz (B8).
  Not visible: 1800/2100/2600 MHz LTE or 3.5 GHz 5G (n78).
- [ ] Band scanner: PSD sweep of the 700/800/900 MHz downlink bands, carrier
      detection with bandwidth estimate, operator label from the Swedish band plan
- [ ] LTE cell search: PSS/SSS → PCI, timing, CFO, RSRP/SINR; MIB (bandwidth, SFN)
- [ ] 5G NR (n28, 15 kHz SCS) SSB search: PSS/SSS → NR PCI, SSB RSRP
- [ ] Dongle ppm calibration from LTE carriers (applies to all modules)
- [ ] OpenCelliD tower database (MCC 240), downloaded once with the user's token
      (online switch), then used offline: tower/site map layer
- [ ] UI: map with towers, heard-cells list, band chart, scan/search controls
- Limits: without SIB1 (needs the full channel bandwidth) the global cell ID
  is unknown, so heard cells (PCI) can't be matched to a specific
  OpenCelliD tower. Association is by operator, technology and distance only.

## Cross-cutting _(UPCOMING)_
- Spectrum/waterfall view (`rtl_power` or native FFT) shared by all modules
- Shared map layers (aircraft + vessels together)
- Offline tile packs (MBTiles) for detailed basemaps
- Packaging: single binary + launchd/systemd unit; Raspberry Pi target

## Hardware notes
- Current: RTL-SDR v3 + stock dipole kit. 1090 MHz reception is limited by
  antenna placement (see the RX panel's SNR).
- Recommended portable kit: telescopic wideband whip (Diamond SRH789 /
  ANT500) on a magnetic base, a compact 1090 MHz ground plane + filtered LNA
  (bias-tee), and a 1–3 m SMA extension. A second dongle allows running
  modules side by side.
