// adsbsim synthesizes a realistic AVR-MLAT replay file of air traffic
// around Stockholm Arlanda (ESSA). Each line is "@<12 hex 12MHz ticks><hex>;"
// so the Replay source can pace it in real time.
//
// Usage: go run ./tools/adsbsim -o testdata/adsb-sample.avr -dur 600
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"sort"
	"strings"

	"github.com/hugodrak/rfSuite/internal/modules/adsb"
)

// Receiver / airport reference.
const (
	refLat = 59.6519
	refLon = 17.9186
)

type wp struct {
	lat, lon float64
	alt      float64 // ft
	gs       float64 // kt
}

type plane struct {
	icao      uint32
	call      string
	cat       string
	squawk    string
	start     float64 // sim time (s); may be negative (already en route)
	wps       []wp
	land      bool // stop transmitting at last waypoint
	modeSOnly bool
	emergAt   float64 // >0: squawk 7700 + TC28 from this time
	emergSq   string

	// state
	lat, lon, alt, gs, trk, vr float64
	wpi                        int
	active, done               bool
	odd                        bool
	nPos, nVel, nID, nDF11     float64
	nDF4, nDF5, nEm            float64
}

type ev struct {
	t   float64
	msg []byte
	sig float64 // dBFS; 0 = none (noise marker line)
}

func dest(brg, distNM float64) (float64, float64) {
	const r = 3440.065
	d := distNM / r
	b := brg * math.Pi / 180
	la1 := refLat * math.Pi / 180
	lo1 := refLon * math.Pi / 180
	la2 := math.Asin(math.Sin(la1)*math.Cos(d) + math.Cos(la1)*math.Sin(d)*math.Cos(b))
	lo2 := lo1 + math.Atan2(math.Sin(b)*math.Sin(d)*math.Cos(la1), math.Cos(d)-math.Sin(la1)*math.Sin(la2))
	return la2 * 180 / math.Pi, lo2 * 180 / math.Pi
}

func p(brg, dist, alt, gs float64) wp {
	la, lo := dest(brg, dist)
	return wp{la, lo, alt, gs}
}

func distNM(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 3440.065
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp := p2 - p1
	dl := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}

func bearing(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dl := (lon2 - lon1) * math.Pi / 180
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

// arrival: enter at (brg, dist) at cruise, via an initial approach fix on
// the same side, then a 10 nm final for runway 01L/01R (track 010).
func arrival(icao uint32, call, cat, sq string, start, brg, dist, alt float64) *plane {
	iafBrg := 190 + 0.5*angNorm(brg-190)
	return &plane{icao: icao, call: call, cat: cat, squawk: sq, start: start, land: true, wps: []wp{
		p(brg, dist, alt, 450),
		p(brg, dist*0.55, alt*0.5, 320),
		p(iafBrg, 28, 9000, 250),
		p(190, 11, 3000, 180),
		p(190, 1.0, 50, 140),
	}}
}

// departure from runway 01R, climbing out then turning to exit bearing.
func departure(icao uint32, call, cat, sq string, start, exitBrg, cruise float64) *plane {
	return &plane{icao: icao, call: call, cat: cat, squawk: sq, start: start, wps: []wp{
		p(195, 0.8, 300, 150),
		p(10, 5, 4000, 220),
		p(exitBrg, 35, 19000, 310),
		p(exitBrg, 260, cruise, 460),
	}}
}

// overflight between two points on a circle around ESSA, optionally via a
// mid waypoint to give a gentle curve.
func overflight(icao uint32, call, cat, sq string, start, inBrg, inDist, outBrg, outDist, alt, gs float64, mid *wp) *plane {
	w := []wp{p(inBrg, inDist, alt, gs)}
	if mid != nil {
		w = append(w, *mid)
	}
	w = append(w, p(outBrg, outDist, alt, gs))
	return &plane{icao: icao, call: call, cat: cat, squawk: sq, start: start, wps: w}
}

func angNorm(a float64) float64 { return math.Mod(a+540, 360) - 180 }

func scenario() []*plane {
	mid := func(brg, dist, alt, gs float64) *wp { w := p(brg, dist, alt, gs); return &w }
	ps := []*plane{
		// arrivals
		arrival(0x3C6DD4, "DLH2YK", "A3", "2153", -120, 200, 150, 36000),
		arrival(0x484C55, "KLM1173", "A3", "2165", -40, 225, 170, 37000),
		arrival(0x4007F2, "BAW772", "A3", "2171", 60, 240, 190, 35000),
		arrival(0x896181, "UAE91", "A5", "2204", -300, 150, 210, 38000),
		arrival(0x06A0A7, "QTR169", "A5", "2211", 150, 135, 200, 39000),
		arrival(0x461F3A, "FIN815", "A3", "2234", -60, 75, 120, 26000),
		arrival(0x394A0C, "AFR1262", "A3", "2246", 220, 215, 200, 36000),
		arrival(0x4ACA8E, "SAS1424", "A3", "2252", 300, 250, 120, 24000),
		arrival(0x4BA9C2, "THY1PH", "A3", "2263", 360, 165, 210, 37000),
		// departures
		departure(0x4ACA21, "SAS1417", "A3", "4521", -90, 225, 34000),
		departure(0x4CA7B4, "RYR5HG", "A3", "4532", 40, 200, 37000),
		departure(0x47A1B2, "NAX4KT", "A3", "4544", 130, 280, 33000),
		departure(0x4AC0F7, "SAS903", "A5", "4556", 250, 300, 35000),
		departure(0x471F45, "WZZ1TW", "A3", "4567", 380, 175, 36000),
		departure(0x4ACB31, "SAS26P", "A3", "4573", 470, 60, 31000),
		// high overflights
		overflight(0x71BE11, "KAL907", "A5", "1000", -200, 60, 220, 250, 230, 35000, 485, mid(0, 30, 35000, 485)),
		overflight(0x780A3D, "CPA257", "A5", "1000", 0, 50, 230, 235, 230, 37000, 490, nil),
		overflight(0x461E21, "FIN5LP", "A3", "2621", -150, 95, 200, 280, 200, 37000, 455, mid(150, 20, 37000, 455)),
		overflight(0x4D0105, "CLX7781", "A5", "2632", 90, 320, 220, 140, 220, 33000, 470, nil),
		overflight(0x800C47, "AIC173", "A5", "1000", 200, 100, 230, 290, 230, 39000, 480, mid(30, 60, 39000, 480)),
		// military (US Air Force C-17, German Air Force A400M)
		overflight(0xAE07D1, "RCH471", "A5", "6101", -100, 260, 210, 70, 210, 31000, 430, mid(330, 40, 31000, 430)),
		overflight(0x3F4A12, "GAF681", "A5", "6114", 160, 185, 200, 30, 200, 24000, 330, mid(110, 25, 24000, 330)),
		// general aviation / helicopter (VFR)
		{icao: 0x4A9E2C, call: "SEMLB", cat: "A1", squawk: "7000", start: -30, wps: []wp{
			p(160, 18, 2500, 110), p(110, 10, 2500, 110), p(40, 16, 3000, 110), p(330, 20, 2500, 110), p(240, 18, 2500, 110), p(160, 18, 2500, 110),
		}},
		{icao: 0x4AB5E0, call: "POLIS21", cat: "A7", squawk: "7000", start: 0, wps: []wp{
			p(180, 20, 1500, 110), p(175, 12, 1200, 110), p(185, 14, 1000, 40), p(178, 13, 1000, 40), p(180, 25, 1500, 120), p(180, 20, 1500, 110),
		}},
	}
	// Mode S only (no ADS-B): visible by address/squawk/altitude, no position.
	ms := &plane{icao: 0x4A96B3, call: "", cat: "", squawk: "7000", start: 0, modeSOnly: true, wps: []wp{
		p(90, 25, 3500, 120), p(200, 25, 3500, 120), p(320, 25, 3500, 120), p(90, 25, 3500, 120),
	}}
	ps = append(ps, ms)
	// Emergency: diverting, declares 7700 two minutes in.
	em := arrival(0x47A3F1, "NAX5AB", "A3", "2275", -200, 300, 160, 34000)
	em.emergAt = 120
	em.emergSq = "7700"
	ps = append(ps, em)
	// shift everything earlier so the replay opens with busy airspace
	for _, pl := range ps {
		pl.start -= 120
	}
	return ps
}

func (pl *plane) init() {
	w := pl.wps[0]
	pl.lat, pl.lon, pl.alt, pl.gs = w.lat, w.lon, w.alt, w.gs
	pl.wpi = 1
	pl.trk = bearing(pl.lat, pl.lon, pl.wps[1].lat, pl.wps[1].lon)
	pl.active = true
}

func (pl *plane) step(dt float64) {
	if pl.wpi >= len(pl.wps) {
		if pl.land {
			pl.done = true
			return
		}
	} else {
		w := pl.wps[pl.wpi]
		d := distNM(pl.lat, pl.lon, w.lat, w.lon)
		capture := 1.5
		if pl.land && pl.wpi == len(pl.wps)-1 {
			capture = 0.3
		}
		if d < capture {
			pl.wpi++
			if pl.wpi >= len(pl.wps) && pl.land {
				pl.done = true
				return
			}
			if pl.wpi < len(pl.wps) {
				w = pl.wps[pl.wpi]
			}
		}
		// heading
		want := bearing(pl.lat, pl.lon, w.lat, w.lon)
		turn := angNorm(want - pl.trk)
		rate := 3.0 // standard rate turn, deg/s
		if pl.cat == "A7" {
			rate = 6
		}
		turn = math.Max(-rate*dt, math.Min(rate*dt, turn))
		pl.trk = math.Mod(pl.trk+turn+360, 360)
		// altitude: aim to arrive at target altitude at the waypoint
		tleft := math.Max(d/math.Max(pl.gs, 60)*3600, 1)
		vr := (w.alt - pl.alt) / tleft * 60
		maxClimb, maxDesc := 2800.0, -2200.0
		if pl.cat == "A1" || pl.cat == "A7" {
			maxClimb, maxDesc = 700, -700
		}
		vr = math.Max(maxDesc, math.Min(maxClimb, vr))
		pl.vr = vr
		pl.alt += vr / 60 * dt
		// speed
		ds := w.gs - pl.gs
		pl.gs += math.Max(-1.2*dt, math.Min(1.2*dt, ds))
	}
	if pl.wpi >= len(pl.wps) {
		pl.vr = 0
	}
	d := pl.gs * dt / 3600 // nm
	t := pl.trk * math.Pi / 180
	pl.lat += d * math.Cos(t) / 60
	pl.lon += d * math.Sin(t) / 60 / math.Cos(pl.lat*math.Pi/180)
	if distNM(refLat, refLon, pl.lat, pl.lon) > 240 && pl.wpi > 1 {
		pl.done = true
	}
}

// received models reception: distance falloff plus radio horizon.
func received(rng *rand.Rand, pl *plane) bool {
	d := distNM(refLat, refLon, pl.lat, pl.lon)
	horizon := 1.23*math.Sqrt(math.Max(pl.alt, 0)) + 1.23*math.Sqrt(150)
	if d > horizon {
		return false
	}
	pr := 0.97 - 0.75*math.Pow(d/220, 2)
	return rng.Float64() < math.Max(pr, 0.08)
}

func main() {
	out := flag.String("o", "testdata/adsb-sample.avr", "output file")
	dur := flag.Float64("dur", 600, "duration in seconds")
	seed := flag.Uint64("seed", 1090, "random seed")
	flag.Parse()

	rng := rand.New(rand.NewPCG(*seed, 42))
	planes := scenario()
	var evs []ev
	const dt = 0.05
	emit := func(t float64, pl *plane, msg []byte) {
		if !received(rng, pl) {
			return
		}
		r := rng.Float64()
		switch {
		case r < 0.01 && len(msg) == 14: // single bit error, repairable
			bit := 5 + rng.IntN(107)
			msg[bit/8] ^= 1 << (7 - bit%8)
		case r < 0.013: // garbled beyond repair
			msg[1+rng.IntN(len(msg)-1)] ^= byte(1 + rng.IntN(255))
			msg[len(msg)-1] ^= 0x5A
		}
		// free-space falloff: ~-8 dBFS at 5 nm, clipped near ADC full scale
		d := math.Max(distNM(refLat, refLon, pl.lat, pl.lon), 0.3)
		sig := -8 - 20*math.Log10(d/5) + rng.NormFloat64()*1.5
		sig = math.Max(math.Min(sig, -0.5), -38)
		evs = append(evs, ev{t, msg, sig})
	}
	for _, pl := range planes {
		pl.init()
		// randomize phases so transponders are not in lockstep
		t0 := math.Max(pl.start, 0)
		pl.nPos = t0 + rng.Float64()*0.5
		pl.nVel = t0 + rng.Float64()*0.5
		pl.nID = t0 + rng.Float64()*5
		pl.nDF11 = t0 + rng.Float64()
		pl.nDF4 = t0 + rng.Float64()*4
		pl.nDF5 = t0 + rng.Float64()*6
		pl.nEm = t0
		for t := pl.start; t < *dur && !pl.done; t += dt {
			pl.step(dt)
			if pl.done || t < 0 {
				continue
			}
			sq := pl.squawk
			emerg := pl.emergAt > 0 && t >= pl.emergAt
			if emerg {
				sq = pl.emergSq
			}
			alt := int(math.Round(pl.alt))
			airborne := true
			if !pl.modeSOnly {
				if t >= pl.nPos {
					emit(t, pl, adsb.EncodeAirbornePos(pl.icao, pl.lat, pl.lon, alt, pl.odd))
					pl.odd = !pl.odd
					pl.nPos += 0.4 + rng.Float64()*0.2
				}
				if t >= pl.nVel {
					emit(t, pl, adsb.EncodeVelocity(pl.icao, pl.gs, pl.trk, int(pl.vr)))
					pl.nVel += 0.8 + rng.Float64()*0.4
				}
				if t >= pl.nID {
					emit(t, pl, adsb.EncodeIdent(pl.icao, pl.cat, pl.call))
					pl.nID += 4.8 + rng.Float64()*0.4
				}
				if emerg && t >= pl.nEm {
					emit(t, pl, adsb.EncodeEmergency(pl.icao, 1, sq))
					pl.nEm = t + 2.5
				}
			}
			if t >= pl.nDF11 {
				iid := 0
				if rng.IntN(4) == 0 {
					iid = 1 + rng.IntN(15) // radar interrogator IDs
				}
				emit(t, pl, adsb.EncodeDF11(pl.icao, iid, airborne))
				pl.nDF11 += 0.9 + rng.Float64()*0.2
			}
			if t >= pl.nDF4 {
				emit(t, pl, adsb.EncodeDF4(pl.icao, alt))
				pl.nDF4 += 2 + rng.Float64()*6
			}
			if t >= pl.nDF5 {
				emit(t, pl, adsb.EncodeDF5(pl.icao, sq))
				pl.nDF5 += 3 + rng.Float64()*8
			}
		}
	}
	// noise floor markers every 10 s (understood by rfSuite's Replay)
	for t := 0.0; t < *dur; t += 10 {
		evs = append(evs, ev{t: t, sig: -32.5 + rng.NormFloat64()*0.4})
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].t < evs[j].t })

	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	w := bufio.NewWriter(f)
	for _, e := range evs {
		if e.msg == nil {
			fmt.Fprintf(w, "#noise %.1f\n", e.sig)
			continue
		}
		ticks := uint64(e.t * 12e6)
		fmt.Fprintf(w, "@%012X%s;#%.1f\n", ticks&0xFFFFFFFFFFFF, strings.ToUpper(fmt.Sprintf("%x", e.msg)), e.sig)
	}
	if err := w.Flush(); err != nil {
		log.Fatal(err)
	}
	f.Close()
	log.Printf("wrote %d frames for %d aircraft over %.0f s to %s", len(evs), len(planes), *dur, *out)
}
