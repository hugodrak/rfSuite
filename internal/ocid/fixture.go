package ocid

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"math"
	"math/rand/v2"
)

// Fixture returns a deterministic synthetic tower set around Stockholm,
// served (flagged synthetic) when the source is sim and no real DB is
// installed. It is NOT real tower data.
func Fixture() []Rec {
	rng := rand.New(rand.NewPCG(240, 59))
	const lat0, lon0 = 59.3293, 18.0686
	mncs := []uint16{1, 2, 7, 8, 24}
	var recs []Rec
	cellID := uint64(1_000_000)
	for s := range 80 {
		// sites spread out to ~25 km, denser in the centre
		r := 25.0 * math.Pow(rng.Float64(), 1.6)
		a := rng.Float64() * 2 * math.Pi
		lat := lat0 + r/111.32*math.Sin(a)
		lon := lon0 + r/(111.32*math.Cos(lat0*math.Pi/180))*math.Cos(a)
		ops := 1 + rng.IntN(3)
		for o := range ops {
			mnc := mncs[(s+o)%len(mncs)]
			for range 1 + rng.IntN(3) { // sectors
				radio := RadioLTE
				switch v := rng.IntN(10); {
				case v < 2:
					radio = RadioNR
				case v < 3:
					radio = RadioGSM
				case v < 4:
					radio = RadioUMTS
				}
				cellID += uint64(1 + rng.IntN(40))
				recs = append(recs, Rec{
					Lat: float32(lat + (rng.Float64()-0.5)*0.0002), Lon: float32(lon + (rng.Float64()-0.5)*0.0004),
					Cell: cellID, Area: uint32(10000 + s*7 + int(mnc)), Range: uint32(500 + rng.IntN(4000)),
					Samples: uint32(1 + rng.IntN(800)), Updated: uint32(1_760_000_000 + rng.IntN(20_000_000)),
					MNC: mnc, Radio: radio})
			}
		}
	}
	return recs
}

// FixtureCSV renders records as a gzip'd OpenCelliD CSV (with header when
// header is true); used by tests.
func FixtureCSV(recs []Rec, header bool) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if header {
		fmt.Fprintln(gz, "radio,mcc,net,area,cell,unit,lon,lat,range,samples,changeable,created,updated,averageSignal")
	}
	for _, r := range recs {
		fmt.Fprintf(gz, "%s,%d,%d,%d,%d,,%.6f,%.6f,%d,%d,1,%d,%d,0\n", RadioName(r.Radio), MCC, r.MNC, r.Area, r.Cell,
			r.Lon, r.Lat, r.Range, r.Samples, r.Updated-1000, r.Updated)
	}
	gz.Close()
	return b.Bytes()
}
