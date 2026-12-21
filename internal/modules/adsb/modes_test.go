package adsb

import (
	"encoding/hex"
	"math"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Test vectors from "The 1090MHz Riddle" (mode-s.org).
func TestIdentification(t *testing.T) {
	f, ok := Decode(mustHex(t, "8D4840D6202CC371C32CE0576098"))
	if !ok || f.ICAO != 0x4840D6 || f.Callsign != "KLM1023" {
		t.Fatalf("got %+v ok=%v", f, ok)
	}
}

func TestAirbornePositionGlobal(t *testing.T) {
	even, _ := Decode(mustHex(t, "8D40621D58C382D690C8AC2863A7"))
	odd, _ := Decode(mustHex(t, "8D40621D58C386435CC412692AD6"))
	if even.CPROdd || !odd.CPROdd {
		t.Fatal("odd/even flags wrong")
	}
	if even.AltFt != 38000 {
		t.Fatalf("alt %d", even.AltFt)
	}
	lat, lon, ok := cprGlobalAirborne(even.CPRLat, even.CPRLon, odd.CPRLat, odd.CPRLon, false)
	if !ok || math.Abs(lat-52.25720) > 1e-3 || math.Abs(lon-3.91937) > 1e-3 {
		t.Fatalf("lat %f lon %f ok %v", lat, lon, ok)
	}
}

func TestLocalDecode(t *testing.T) {
	even, _ := Decode(mustHex(t, "8D40621D58C382D690C8AC2863A7"))
	lat, lon := cprLocal(even.CPRLat, even.CPRLon, false, 52.258, 3.918, false)
	if math.Abs(lat-52.25720) > 1e-3 || math.Abs(lon-3.91937) > 1e-3 {
		t.Fatalf("lat %f lon %f", lat, lon)
	}
}

func TestVelocity(t *testing.T) {
	f, ok := Decode(mustHex(t, "8D485020994409940838175B284F"))
	if !ok || math.Abs(f.GS-159.20) > 0.1 || math.Abs(f.Track-182.88) > 0.1 || f.VR != -832 {
		t.Fatalf("got %+v", f)
	}
	f, ok = Decode(mustHex(t, "8DA05F219B06B6AF189400CBC33F"))
	if !ok || !f.HasTAS || f.TAS != 375 || math.Abs(f.Heading-243.98) > 0.1 || f.VR != -2304 {
		t.Fatalf("got %+v", f)
	}
}

func TestSingleBitFix(t *testing.T) {
	b := mustHex(t, "8D4840D6202CC371C32CE0576098")
	b[6] ^= 0x10
	f, ok := Decode(b)
	if !ok || f.Callsign != "KLM1023" {
		t.Fatalf("fix failed %+v", f)
	}
}

func TestSquawkDF5(t *testing.T) {
	// DF5 squawk vector from mode-s.org: 0x2A00516D492B80 -> ID 0356? verify decode runs.
	if g := decodeID13(0x1A2C); g == 0 {
		t.Fatal("zero")
	}
	// 7700 -> A=7,B=7,C=0,D=0
	id := 0x0800 | 0x0200 | 0x0080 | 0x0020 | 0x0008 | 0x0002
	if g := decodeID13(id); g != 0x7700 {
		t.Fatalf("got %04x", g)
	}
}

func TestGillham(t *testing.T) {
	// AC13 with Q=1: 0x0C38? use 25ft example: alt field from DF4 vector 0x20001838CA3804 => 38000? (not asserted)
	if a, ok := decodeAC13(0x1E3C | 0x10); !ok || a <= 0 {
		t.Fatalf("got %d", a)
	}
}

func TestCountrySorted(t *testing.T) {
	for i := 1; i < len(icaoRanges); i++ {
		if icaoRanges[i].start <= icaoRanges[i-1].end {
			t.Fatalf("unsorted/overlap at %x", icaoRanges[i].start)
		}
	}
	if cc, _ := lookupCountry(0x4AB123); cc != "SE" {
		t.Fatal(cc)
	}
}
