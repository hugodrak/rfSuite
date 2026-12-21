// aissim synthesizes a timestamped AIS NMEA replay file of ship traffic
// around Stockholm: the Saltsjön/Lidingö approaches and the archipelago
// fairway to Vaxholm and Furusund. Each line carries an NMEA 4 tag block
// with the unix-ms time and a signal level, so the replay source paces it
// in real time and the RX stats show plausible levels.
//
// Usage: go run ./tools/aissim -o testdata/ais-sample.nmea -dur 600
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
	"time"

	"github.com/hugodrak/rfSuite/internal/modules/ais"
)

// Receiver reference (central Stockholm).
const (
	refLat = 59.34212
	refLon = 18.03557
)

type pt struct{ lat, lon float64 }

// Fairway waypoints (approximate, in water).
var (
	stadsgarden = pt{59.3165, 18.0930}
	strom       = pt{59.3290, 18.0790}
	saltsjon    = pt{59.3200, 18.1200}
	blockhus    = pt{59.3200, 18.1580}
	fjader      = pt{59.3255, 18.1800}
	vartahamnen = pt{59.3505, 18.1105}
	lillaVartan = pt{59.3400, 18.1330}
	frihamnen   = pt{59.3430, 18.1180}
	hoggarn     = pt{59.3480, 18.2650}
	oxdjupet    = pt{59.3820, 18.3170}
	vaxholm     = pt{59.4010, 18.3520}
	kodjupet    = pt{59.4600, 18.4700}
	tralhavet   = pt{59.5600, 18.6900}
	furusund    = pt{59.6620, 18.9150}
	soderarm    = pt{59.7500, 19.3800}
	nacka       = pt{59.3150, 18.1650}
	saltsjobad  = pt{59.2780, 18.3100}
	baggens     = pt{59.2950, 18.2600}
	lidingoN    = pt{59.3720, 18.1850}
	askrikefj   = pt{59.3800, 18.2300}
	sandhamn    = pt{59.2880, 18.9100}
	moja        = pt{59.4300, 18.8800}
)

var ferryRoute = []pt{vartahamnen, lillaVartan, blockhus, fjader, hoggarn, oxdjupet, vaxholm, kodjupet, tralhavet, furusund, soderarm}
var vikingRoute = []pt{stadsgarden, saltsjon, blockhus, fjader, hoggarn, oxdjupet, vaxholm, kodjupet, tralhavet, furusund, soderarm}

type kind int

const (
	classA kind = iota
	classB
	base
	aton
	sar
)

type vessel struct {
	k        kind
	mmsi     uint32
	st       ais.Static
	route    []pt
	speed    float64 // knots
	nav      int
	offset   float64 // start position along the route (fraction 0..1)
	pingpong bool
	aidType  int
	virtual  bool
	altM     int
	rate     float64 // position report interval (s)
	use19    bool    // class B sending type 19 instead of 18/24
	use27    bool    // also send type 27

	// state
	segLen []float64
	total  float64
}

func (v *vessel) init() {
	v.segLen = v.segLen[:0]
	v.total = 0
	for i := 1; i < len(v.route); i++ {
		d := distNM(v.route[i-1], v.route[i])
		v.segLen = append(v.segLen, d)
		v.total += d
	}
}

// pos returns the position and course at sim time t.
func (v *vessel) pos(t float64) (pt, float64, float64) {
	if len(v.route) == 1 || v.speed == 0 {
		return v.route[0], 0, 0
	}
	d := v.offset*v.total + v.speed*t/3600
	forward := true
	if v.pingpong {
		cycle := math.Mod(d, 2*v.total)
		if cycle > v.total {
			cycle, forward = 2*v.total-cycle, false
		}
		d = cycle
	} else {
		d = math.Mod(d, v.total)
	}
	for i, l := range v.segLen {
		if d <= l || i == len(v.segLen)-1 {
			a, b := v.route[i], v.route[i+1]
			f := math.Min(1, d/l)
			p := pt{a.lat + (b.lat-a.lat)*f, a.lon + (b.lon-a.lon)*f}
			c := bearing(a, b)
			if !forward {
				c = math.Mod(c+180, 360)
			}
			return p, c, v.speed
		}
		d -= l
	}
	return v.route[0], 0, 0
}

func distNM(a, b pt) float64 {
	const r = 3440.065
	p1, p2 := a.lat*math.Pi/180, b.lat*math.Pi/180
	dp, dl := p2-p1, (b.lon-a.lon)*math.Pi/180
	h := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Sqrt(h))
}

func bearing(a, b pt) float64 {
	p1, p2 := a.lat*math.Pi/180, b.lat*math.Pi/180
	dl := (b.lon - a.lon) * math.Pi / 180
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

func st(mmsi uint32, imo int, cs, name string, typ, bow, stern, port, stbd int, dest string, dr float64) ais.Static {
	return ais.Static{MMSI: mmsi, IMO: imo, Callsign: cs, Name: name, ShipType: typ, Bow: bow, Stern: stern,
		Port: port, Stbd: stbd, Dest: dest, Draught: dr, ETAMonth: 12, ETADay: 14, ETAHour: 7, ETAMin: 30, Vendor: "SIM"}
}

func fleet() []*vessel {
	r := func(p ...pt) []pt { return p }
	vs := []*vessel{
		// large passenger ferries (Tallink/Viking/Birka-style)
		{k: classA, mmsi: 276811000, st: st(276811000, 9565041, "ESIY", "BALTIC STAR", 60, 160, 52, 16, 16, "EE TLL", 7.1), route: ferryRoute, speed: 16, offset: 0.35, pingpong: true, rate: 4},
		{k: classA, mmsi: 265410000, st: st(265410000, 9281281, "SLEZ", "NORDIC SERENADE", 69, 150, 53, 15, 16, "FI MHQ", 6.8), route: vikingRoute, speed: 14, offset: 0.15, pingpong: true, rate: 4},
		{k: classA, mmsi: 230982000, st: st(230982000, 9586617, "OJTG", "AURORA BOREAL", 60, 160, 58, 16, 16, "FIHEL", 7.0), route: vikingRoute, speed: 17, offset: 0.7, pingpong: true, rate: 3, use27: true},
		{k: classA, mmsi: 266345000, st: st(266345000, 9184019, "SFKL", "ARCHIPELAGO QUEEN", 60, 130, 47, 14, 14, "STOCKHOLM", 6.2), route: r(vartahamnen), nav: 5, rate: 180},
		{k: classA, mmsi: 276542000, st: st(276542000, 9364722, "ESNB", "VIKTORIA BALTICA", 60, 150, 43, 15, 14, "STOCKHOLM", 6.6), route: r(stadsgarden), nav: 5, rate: 180},
		// archipelago passenger boats (Waxholmsbolaget-style)
		{k: classA, mmsi: 265522100, st: st(265522100, 0, "SFBA", "WAXHOLM III", 60, 28, 10, 4, 4, "VAXHOLM", 2.3), route: r(strom, saltsjon, blockhus, fjader, hoggarn, oxdjupet, vaxholm), speed: 13, offset: 0.2, pingpong: true, rate: 6},
		{k: classA, mmsi: 265522200, st: st(265522200, 0, "SFBB", "SANDHAMN EXPRESS", 40, 25, 8, 3, 4, "SANDHAMN", 1.8), route: r(strom, saltsjon, nacka, baggens, saltsjobad, sandhamn), speed: 24, offset: 0.5, pingpong: true, rate: 3},
		{k: classA, mmsi: 265522300, st: st(265522300, 0, "SFBC", "MOJA FARJAN", 60, 22, 8, 3, 3, "MOJA", 1.9), route: r(vaxholm, kodjupet, moja), speed: 11, offset: 0.4, pingpong: true, rate: 6},
		{k: classA, mmsi: 265522400, st: st(265522400, 0, "SFBD", "DJURGARDEN 7", 60, 18, 6, 3, 3, "SLUSSEN", 1.4), route: r(strom, pt{59.3245, 18.0960}), speed: 7, offset: 0.1, pingpong: true, rate: 10},
		// cargo / tankers
		{k: classA, mmsi: 305667000, st: st(305667000, 9457359, "V2FN7", "HANSA CARRIER", 70, 110, 30, 10, 11, "SE STO", 7.4), route: r(soderarm, furusund, tralhavet, kodjupet, vaxholm, oxdjupet, hoggarn, fjader, blockhus, lillaVartan, frihamnen), speed: 11, offset: 0.6, rate: 10},
		{k: classA, mmsi: 244870000, st: st(244870000, 9311787, "PBQX", "NOORD STAR", 79, 85, 22, 7, 8, "SESTO LOUDDEN", 5.6), route: r(frihamnen), nav: 5, rate: 180},
		{k: classA, mmsi: 255806000, st: st(255806000, 9433688, "CQKD", "BALTIC TRADER", 70, 120, 28, 11, 10, "FI KOK", 6.9), route: r(frihamnen, lillaVartan, blockhus, fjader, hoggarn, oxdjupet, vaxholm, kodjupet, tralhavet, furusund, soderarm), speed: 10, offset: 0.25, rate: 10},
		{k: classA, mmsi: 219018000, st: st(219018000, 9367853, "OWJF2", "NORDIC TANKER", 80, 105, 25, 9, 10, "SE NYN", 8.1), route: r(tralhavet), nav: 1, rate: 180},
		{k: classA, mmsi: 636017522, st: st(636017522, 9508121, "D5KK7", "AMBER LIGHT", 82, 140, 39, 13, 14, "SESTO", 9.2), route: r(soderarm, furusund, tralhavet), speed: 9, offset: 0.1, rate: 10},
		// tugs, pilots, service
		{k: classA, mmsi: 265630100, st: st(265630100, 0, "SGAA", "VARTAN TUG", 52, 20, 8, 5, 5, "", 3.5), route: r(vartahamnen, frihamnen, lillaVartan), speed: 6, offset: 0.3, pingpong: true, rate: 6},
		{k: classA, mmsi: 265630200, st: st(265630200, 0, "SGAB", "HAMNBOGSER 2", 52, 18, 7, 5, 4, "", 3.2), route: r(frihamnen), nav: 0, rate: 30},
		{k: classA, mmsi: 265630300, st: st(265630300, 0, "SGAC", "PILOT 744 SE", 50, 14, 5, 3, 2, "", 1.5), route: r(vaxholm, kodjupet, tralhavet, furusund), speed: 22, offset: 0.5, pingpong: true, rate: 3},
		{k: classA, mmsi: 265630400, st: st(265630400, 0, "SGAD", "PILOT 745 SE", 50, 14, 5, 3, 2, "", 1.5), route: r(vaxholm), nav: 5, rate: 180},
		{k: classA, mmsi: 265630500, st: st(265630500, 0, "SGAE", "RESCUE STOCKHOLM", 51, 12, 4, 2, 2, "", 1.0), route: r(lidingoN, askrikefj, vaxholm), speed: 18, offset: 0.4, pingpong: true, rate: 4},
		{k: classA, mmsi: 265630600, st: st(265630600, 0, "SGAF", "KBV 312", 55, 40, 12, 5, 5, "", 2.8), route: r(furusund, moja, sandhamn), speed: 14, offset: 0.2, pingpong: true, rate: 5},
		// leisure / small craft (class B)
		{k: classB, mmsi: 265712340, st: st(265712340, 0, "SC1234", "LILLA MY", 37, 8, 3, 2, 2, "", 0), route: r(fjader, nacka, baggens), speed: 6, offset: 0.2, pingpong: true, rate: 30},
		{k: classB, mmsi: 265712341, st: st(265712341, 0, "SC2345", "SJOBRIS", 36, 10, 2, 2, 2, "", 0), route: r(lidingoN, askrikefj, vaxholm), speed: 5, offset: 0.6, pingpong: true, rate: 30},
		{k: classB, mmsi: 265712342, st: st(265712342, 0, "SC3456", "HAVSORN", 37, 9, 3, 2, 2, "", 0), route: r(saltsjobad, baggens), speed: 7, offset: 0.4, pingpong: true, rate: 30, use19: true},
		{k: classB, mmsi: 230712343, st: st(230712343, 0, "OH1234", "MERITUULI", 36, 11, 3, 2, 2, "", 0), route: r(vaxholm), nav: 15, rate: 180},
		{k: classB, mmsi: 265712344, st: st(265712344, 0, "SC4567", "FJADERHOLM TAXI", 37, 7, 3, 1, 2, "", 0), route: r(strom, fjader), speed: 18, offset: 0.1, pingpong: true, rate: 30},
		{k: classB, mmsi: 265712345, st: st(265712345, 0, "SC5678", "KAJSA", 30, 12, 4, 2, 3, "", 0), route: r(moja, sandhamn), speed: 8, offset: 0.7, pingpong: true, rate: 30},
		// shore infrastructure
		{k: base, mmsi: 2655619, route: r(pt{59.3660, 18.1540}), rate: 10},
		{k: aton, mmsi: 992656001, st: ais.Static{Name: "OXDJUPET W"}, route: r(pt{59.3835, 18.3130}), aidType: 23, rate: 180},
		{k: aton, mmsi: 992656002, st: ais.Static{Name: "KODJUPET LIGHT"}, route: r(pt{59.4580, 18.4650}), aidType: 6, rate: 180},
		{k: aton, mmsi: 992656003, st: ais.Static{Name: "TRALHAVET V-AIS SPECIAL MARK"}, route: r(pt{59.5500, 18.7000}), aidType: 30, virtual: true, rate: 180},
		// SAR helicopter
		{k: sar, mmsi: 111265101, route: r(vaxholm, moja, sandhamn, saltsjobad, vaxholm), speed: 110, rate: 10, altM: 300},
	}
	for _, v := range vs {
		v.init()
		v.st.MMSI = v.mmsi
	}
	return vs
}

type ev struct {
	t     float64
	lines []string
	sig   float64
}

func main() {
	out := flag.String("o", "testdata/ais-sample.nmea", "output file")
	dur := flag.Float64("dur", 600, "duration (s)")
	seed := flag.Uint64("seed", 1, "random seed")
	flag.Parse()

	rng := rand.New(rand.NewPCG(*seed, 7))
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	var evs []ev
	seq := 0
	chA := true
	emit := func(t float64, w *ais.BitWriter, p pt) {
		ch := byte('A')
		if !chA {
			ch = 'B'
		}
		chA = !chA
		lines := ais.EncodeNMEA(w.B, w.N, ch, seq)
		if len(lines) > 1 {
			seq = (seq + 1) % 10
		}
		d := math.Max(distNM(pt{refLat, refLon}, p)*1.852, 0.3) // km
		sig := -12 - 20*math.Log10(d) + rng.NormFloat64()*2
		evs = append(evs, ev{t, lines, math.Max(-55, math.Min(-3, sig))})
	}

	for _, v := range fleet() {
		phase := rng.Float64() * v.rate
		for t := phase; t < *dur; t += v.rate * (0.9 + 0.2*rng.Float64()) {
			p, cog, sog := v.pos(t)
			sec := int(t0.Add(time.Duration(t * float64(time.Second))).Second())
			hdg := int(math.Round(cog+rng.NormFloat64()*2+360)) % 360
			pos := ais.Position{MMSI: v.mmsi, Nav: v.nav, ROT: 0, SOG: sog + rng.NormFloat64()*0.1*boolf(sog > 0), COG: cog, Hdg: hdg, Lat: p.lat, Lon: p.lon, Second: sec}
			if pos.SOG < 0 {
				pos.SOG = 0
			}
			switch v.k {
			case classA:
				typ := 1
				if v.nav == 5 || v.nav == 1 {
					typ = 3
				}
				emit(t, ais.EncodeType1(typ, pos), p)
				if v.use27 && rng.Float64() < 0.1 {
					emit(t+0.5, ais.EncodeType27(v.mmsi, v.nav, p.lat, p.lon, sog, cog), p)
				}
			case classB:
				if v.use19 {
					emit(t, ais.EncodeType19(pos, v.st), p)
				} else {
					pos.Hdg = -1
					emit(t, ais.EncodeType18(pos), p)
				}
			case base:
				ts := t0.Add(time.Duration(t * float64(time.Second)))
				emit(t, ais.EncodeType4(v.mmsi, p.lat, p.lon, ts.Year(), int(ts.Month()), ts.Day(), ts.Hour(), ts.Minute(), ts.Second()), p)
			case aton:
				emit(t, ais.EncodeType21(v.mmsi, v.aidType, v.st.Name, p.lat, p.lon, v.virtual), p)
			case sar:
				emit(t, ais.EncodeType9(v.mmsi, v.altM, sog, cog, p.lat, p.lon, sec), p)
			}
		}
		// static data: first within 30 s, then every 6 min
		if v.k == classA || v.k == classB {
			for t := rng.Float64() * 30; t < *dur; t += 360 {
				p, _, _ := v.pos(t)
				switch {
				case v.k == classA:
					emit(t, ais.EncodeType5(v.st), p)
				case !v.use19:
					emit(t, ais.EncodeType24(0, v.st), p)
					emit(t+0.2, ais.EncodeType24(1, v.st), p)
				}
			}
		}
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].t < evs[j].t })

	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	w := bufio.NewWriter(f)
	fmt.Fprintf(w, "# rfSuite synthetic AIS traffic, Stockholm approaches (aissim, %.0f s)\n", *dur)
	nextNoise := 0.0
	n := 0
	for _, e := range evs {
		if e.t >= nextNoise {
			fmt.Fprintf(w, "#noise %.1f\n", -42+rng.NormFloat64()*0.5)
			nextNoise += 10
		}
		ts := t0.Add(time.Duration(e.t * float64(time.Second)))
		tag := ais.TagBlock(ts, math.Round(e.sig*10)/10)
		for _, l := range e.lines {
			fmt.Fprintf(w, "%s%s\n", tag, l)
			n++
		}
	}
	if err := w.Flush(); err != nil {
		log.Fatal(err)
	}
	f.Close()
	log.Printf("wrote %d sentences (%d messages) to %s", n, len(evs), *out)
}

func boolf(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
