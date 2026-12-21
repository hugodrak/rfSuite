package adsb

import (
	"encoding/hex"
	"math"
	"strings"
	"testing"
)

func TestEncodeIdentRoundTrip(t *testing.T) {
	// Known vector: KLM1023, category A0, CA=5.
	got := hex.EncodeToString(EncodeIdent(0x4840D6, "A0", "KLM1023"))
	if !strings.EqualFold(got, "8D4840D6202CC371C32CE0576098") {
		t.Fatalf("got %s", got)
	}
	f, ok := Decode(EncodeIdent(0x4AB123, "A3", "SAS1234"))
	if !ok || f.ICAO != 0x4AB123 || f.Callsign != "SAS1234" || f.Category != "A3" || !f.AddrVerified {
		t.Fatalf("%+v", f)
	}
}

func TestEncodePositionRoundTrip(t *testing.T) {
	cases := [][3]float64{
		{59.65, 17.92, 35000}, {52.2572, 3.91937, 38000}, {60.9, 24.1, 1200},
		{-33.9, 151.2, 12000}, {40.0, -74.0, 5000}, {59.3, 18.9, -500},
	}
	for _, c := range cases {
		lat, lon, alt := c[0], c[1], int(c[2])
		ef, ok1 := Decode(EncodeAirbornePos(0x123456, lat, lon, alt, false))
		of, ok2 := Decode(EncodeAirbornePos(0x123456, lat, lon, alt, true))
		if !ok1 || !ok2 || ef.CPROdd || !of.CPROdd {
			t.Fatalf("decode failed %v", c)
		}
		if absI(ef.AltFt-alt) > 25 {
			t.Fatalf("alt %d want %d", ef.AltFt, alt)
		}
		for _, oddNewest := range []bool{false, true} {
			la, lo, ok := cprGlobalAirborne(ef.CPRLat, ef.CPRLon, of.CPRLat, of.CPRLon, oddNewest)
			if !ok || math.Abs(la-lat) > 1e-3 || math.Abs(lo-lon) > 1e-3 {
				t.Fatalf("%v: got %f,%f ok=%v", c, la, lo, ok)
			}
		}
		la, lo := cprLocal(ef.CPRLat, ef.CPRLon, false, lat+0.2, lon-0.2, false)
		if math.Abs(la-lat) > 1e-3 || math.Abs(lo-lon) > 1e-3 {
			t.Fatalf("local %v: got %f,%f", c, la, lo)
		}
	}
}

func TestEncodeVelocityRoundTrip(t *testing.T) {
	for _, trk := range []float64{0, 45, 135, 182.9, 270, 359} {
		f, ok := Decode(EncodeVelocity(0xABCDEF, 450, trk, -1600))
		if !ok || math.Abs(f.GS-450) > 1.5 || angDiff(f.Track, trk) > 0.3 || f.VR != -1600 {
			t.Fatalf("trk %v: %+v", trk, f)
		}
	}
}

func TestEncodeSquawkAndAlt(t *testing.T) {
	for _, sq := range []string{"7700", "1200", "0356", "4521", "7777", "0000"} {
		if g := decodeID13(encodeID13(sq)); hex4(g) != sq {
			t.Fatalf("squawk %s -> %s", sq, hex4(g))
		}
		f, ok := Decode(EncodeDF5(0x4AB123, sq))
		if !ok || f.ICAO != 0x4AB123 || f.Squawk != sq || f.AddrVerified {
			t.Fatalf("DF5 %s: %+v", sq, f)
		}
	}
	f, ok := Decode(EncodeDF4(0x4AB123, 36000))
	if !ok || f.ICAO != 0x4AB123 || f.AltFt != 36000 {
		t.Fatalf("DF4 %+v", f)
	}
	f, ok = Decode(EncodeEmergency(0x4AB123, 1, "7700"))
	if !ok || f.Emergency != "general" || f.Squawk != "7700" {
		t.Fatalf("TC28 %+v", f)
	}
	f, ok = Decode(EncodeDF11(0x4AB123, 0, true))
	if !ok || f.ICAO != 0x4AB123 || !f.AddrVerified {
		t.Fatalf("DF11 %+v", f)
	}
	f, ok = Decode(EncodeDF11(0x4AB123, 9, true))
	if !ok || f.ICAO != 0x4AB123 || f.AddrVerified {
		t.Fatalf("DF11 IID %+v", f)
	}
}

func absI(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func angDiff(a, b float64) float64 {
	d := math.Abs(mod(a-b+180, 360) - 180)
	return d
}

func hex4(v int) string {
	const h = "0123456789abcdef"
	return string([]byte{h[v>>12&0xF], h[v>>8&0xF], h[v>>4&0xF], h[v&0xF]})
}
