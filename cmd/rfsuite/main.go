package main

import (
	"context"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hugodrak/rfSuite/internal/acdb"
	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/enrich"
	"github.com/hugodrak/rfSuite/internal/modules/adsb"
	"github.com/hugodrak/rfSuite/internal/modules/ais"
	"github.com/hugodrak/rfSuite/internal/modules/atc"
	"github.com/hugodrak/rfSuite/internal/modules/cell"
	"github.com/hugodrak/rfSuite/internal/modules/fm"
	"github.com/hugodrak/rfSuite/internal/modules/iot"
	"github.com/hugodrak/rfSuite/internal/modules/planned"
	"github.com/hugodrak/rfSuite/internal/modules/tv"
	"github.com/hugodrak/rfSuite/internal/sdr"
	"github.com/hugodrak/rfSuite/internal/server"
	"github.com/hugodrak/rfSuite/web"
)

func main() {
	cfgPath := flag.String("config", "rfsuite.json", "config file path")
	listen := flag.String("listen", "", "override listen address (e.g. 0.0.0.0:8090)")
	source := flag.String("adsb-source", "", "override ADS-B source: rtlsdr|rtl_adsb|avr|beast|replay")
	addr := flag.String("adsb-addr", "", "override ADS-B host:port for avr/beast")
	file := flag.String("adsb-file", "", "override ADS-B replay file")
	record := flag.String("adsb-record", "", "append raw ADS-B frames to this file (AVR-MLAT, replayable)")
	device := flag.String("adsb-device", "", "override ADS-B dongle: index (0, 1, ...) or serial:XXXX")
	aisSource := flag.String("ais-source", "", "override AIS source: rtlsdr|nmea-udp|nmea-tcp|replay")
	aisAddr := flag.String("ais-addr", "", "override AIS address (nmea-udp listen addr, nmea-tcp host:port)")
	aisFile := flag.String("ais-file", "", "override AIS replay file (NMEA)")
	aisRecord := flag.String("ais-record", "", "append received AIS messages to this file (timestamped NMEA, replayable)")
	aisDevice := flag.String("ais-device", "", "override AIS dongle: index (0, 1, ...) or serial:XXXX")
	fmSource := flag.String("fm-source", "", "override FM source: rtltcp|sim (sim = synthetic band, no hardware)")
	fmDevice := flag.String("fm-device", "", "override FM dongle: index (0, 1, ...) or serial:XXXX")
	fmFreq := flag.String("fm-freq", "", "FM frequency to start on (MHz, e.g. 99.3, or Hz)")
	atcSource := flag.String("atc-source", "", "override ATC source: rtltcp|sim (sim = synthetic airband, no hardware)")
	atcDevice := flag.String("atc-device", "", "override ATC dongle: index (0, 1, ...) or serial:XXXX")
	iotSource := flag.String("iot-source", "", "override IoT source: rtl433|replay|net (replay = rtl_433 JSON lines file)")
	iotFile := flag.String("iot-file", "", "override IoT replay file (rtl_433 JSON lines, e.g. testdata/iot-sample.jsonl)")
	iotDevice := flag.String("iot-device", "", "override IoT dongle: index (0, 1, ...) or serial:XXXX")
	cellSource := flag.String("cell-source", "", "override cellular source: rtltcp|sim (sim = synthetic LTE/NR carriers, no hardware)")
	cellDevice := flag.String("cell-device", "", "override cellular dongle: index (0, 1, ...) or serial:XXXX")
	tvSource := flag.String("tv-source", "", "override DVB-T source: rtltcp|sim|ts (sim = synthetic multiplexes, ts = MPEG-TS from a DVB-T2 tuner)")
	tvDevice := flag.String("tv-device", "", "override DVB-T dongle: index (0, 1, ...) or serial:XXXX")
	tvTS := flag.String("tv-ts", "", "MPEG-TS input for -tv-source ts: udp://@239.1.1.1:1234, http://<hdhomerun>:5004/auto/v<ch> or a file")
	atcFreq := flag.String("atc-freq", "", "ATC single-mode channel to start on (MHz, e.g. 118.505 (8.33 name) or 121.5, or Hz)")
	dev := flag.String("dev", "", "serve web assets from this directory (live editing)")
	updateDB := flag.Bool("update-db", false, "download the offline aircraft database (needs internet) and exit")
	flag.Parse()

	store, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if !store.Exists() { // persist defaults on first run
		if err := store.Save(); err != nil {
			log.Printf("config: %v", err)
		}
	}
	// CLI overrides apply to this run only; they are never written to disk.
	for _, o := range []struct {
		name, val string
		field     func(*config.Config) *string
	}{
		{"listen", *listen, func(c *config.Config) *string { return &c.Listen }},
		{"adsb.source", *source, func(c *config.Config) *string { return &c.ADSB.Source }},
		{"adsb.addr", *addr, func(c *config.Config) *string { return &c.ADSB.Addr }},
		{"adsb.file", *file, func(c *config.Config) *string { return &c.ADSB.File }},
		{"adsb.record_file", *record, func(c *config.Config) *string { return &c.ADSB.RecordFile }},
		{"adsb.device", *device, func(c *config.Config) *string { return (*string)(&c.ADSB.Device) }},
		{"ais.source", *aisSource, func(c *config.Config) *string { return &c.AIS.Source }},
		{"ais.addr", *aisAddr, func(c *config.Config) *string { return &c.AIS.Addr }},
		{"ais.file", *aisFile, func(c *config.Config) *string { return &c.AIS.File }},
		{"ais.record_file", *aisRecord, func(c *config.Config) *string { return &c.AIS.RecordFile }},
		{"ais.device", *aisDevice, func(c *config.Config) *string { return (*string)(&c.AIS.Device) }},
		{"fm.source", *fmSource, func(c *config.Config) *string { return &c.FM.Source }},
		{"fm.device", *fmDevice, func(c *config.Config) *string { return (*string)(&c.FM.Device) }},
		{"fm.freq", *fmFreq, func(c *config.Config) *string { return &c.FM.FreqOverride }},
		{"atc.source", *atcSource, func(c *config.Config) *string { return &c.ATC.Source }},
		{"atc.device", *atcDevice, func(c *config.Config) *string { return (*string)(&c.ATC.Device) }},
		{"atc.freq", *atcFreq, func(c *config.Config) *string { return &c.ATC.FreqOverride }},
		{"cell.source", *cellSource, func(c *config.Config) *string { return &c.Cell.Source }},
		{"cell.device", *cellDevice, func(c *config.Config) *string { return (*string)(&c.Cell.Device) }},
		{"tv.source", *tvSource, func(c *config.Config) *string { return &c.TV.Source }},
		{"tv.device", *tvDevice, func(c *config.Config) *string { return (*string)(&c.TV.Device) }},
		{"tv.ts_url", *tvTS, func(c *config.Config) *string { return &c.TV.TSURL }},
		{"iot.source", *iotSource, func(c *config.Config) *string { return &c.IoT.Source }},
		{"iot.file", *iotFile, func(c *config.Config) *string { return &c.IoT.File }},
		{"iot.device", *iotDevice, func(c *config.Config) *string { return (*string)(&c.IoT.Device) }},
	} {
		if o.val != "" {
			store.Override(o.name, o.field, o.val)
		}
	}
	cfg := store.Get()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	reg := core.NewRegistry(ctx)
	reg.DeviceKey = sdr.Key // arbitrate per physical dongle
	ad := adsb.New(store)
	enr := enrich.NewAircraft(cfg.DataDir, func() bool {
		o := store.Get().Online
		return o.Enabled && o.Enrich
	})
	ad.Tracker.SetEnricher(enr.Lookup)
	meta := acdb.New(cfg.DataDir)
	if *updateDB {
		log.Printf("downloading aircraft database from %s", acdb.DBURL)
		if err := meta.Update(); err != nil {
			log.Fatalf("update-db: %v", err)
		}
		log.Printf("aircraft database: %d records", meta.Status().Records)
		return
	}
	go func() {
		t0 := time.Now()
		if err := meta.Load(); err != nil {
			log.Printf("aircraft db: %v", err)
		} else if st := meta.Status(); st.Present {
			log.Printf("aircraft db: %d records loaded in %v", st.Records, time.Since(t0).Round(time.Millisecond))
		} else {
			log.Printf("aircraft db: not installed (run with -update-db or use Settings → Data)")
		}
	}()
	ad.Tracker.SetMetaDB(meta)
	reg.Add(ad)
	reg.Add(ais.New(store))
	reg.Add(fm.New(store))
	reg.Add(atc.New(store))
	reg.Add(cell.New(store))
	reg.Add(iot.New(store))
	reg.Add(tv.New(store))
	for _, m := range planned.Roadmap() {
		reg.Add(m)
	}

	staticFS, _ := fs.Sub(web.FS, ".")
	srv := &server.Server{Reg: reg, Config: store, Static: staticFS, Dev: *dev, Meta: meta}
	hs := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}

	if cfg.ADSB.Autostart {
		if err := reg.Start("adsb"); err != nil {
			log.Printf("adsb autostart: %v", err)
		}
	}
	if cfg.AIS.Autostart {
		if err := reg.Start("ais"); err != nil {
			log.Printf("ais autostart: %v", err)
		}
	}
	if cfg.FM.Autostart {
		if err := reg.Start("fm"); err != nil {
			log.Printf("fm autostart: %v", err)
		}
	}
	if cfg.Cell.Autostart {
		if err := reg.Start("cell"); err != nil {
			log.Printf("cell autostart: %v", err)
		}
	}
	if cfg.TV.Autostart {
		if err := reg.Start("tv"); err != nil {
			log.Printf("tv autostart: %v", err)
		}
	}
	if cfg.IoT.Autostart {
		if err := reg.Start("iot"); err != nil {
			log.Printf("iot autostart: %v", err)
		}
	}
	if cfg.ATC.Autostart {
		if err := reg.Start("atc"); err != nil {
			log.Printf("atc autostart: %v", err)
		}
	}
	go func() {
		log.Printf("rfSuite %s listening on http://%s", server.Version, cfg.Listen)
		if err := hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	log.Printf("shutting down")
	reg.StopAll()
	sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = hs.Shutdown(sctx)
}
