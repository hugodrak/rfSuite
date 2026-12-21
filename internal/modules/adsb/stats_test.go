package adsb

import (
	"bufio"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseAVR(t *testing.T) {
	b, sig := parseAVR("*8D4840D6202CC371C32CE0576098;")
	if len(b) != 14 || sig != -1 {
		t.Fatalf("plain: %x %v", b, sig)
	}
	line := "@00000927BF7F8D4840D6202CC371C32CE0576098;#-12.0"
	b, sig = parseAVR(line)
	if len(b) != 14 || math.Abs(dbfs(sig)+12) > 0.05 {
		t.Fatalf("mlat+sig: %x %v", b, sig)
	}
	if ts, ok := avrTimestamp(line); !ok || ts != 0x00000927BF7F {
		t.Fatalf("ts %x %v", ts, ok)
	}
	if b, _ := parseAVR("#noise -30"); b != nil {
		t.Fatal("comment parsed as frame")
	}
}

func TestRecorderRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rec.avr")
	r, err := openRecorder(path)
	if err != nil {
		t.Fatal(err)
	}
	frames := testFrames()
	for _, f := range frames {
		r.write(f, 0.1)
	}
	r.close()
	fh, _ := os.Open(path)
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	n := 0
	var last uint64
	for sc.Scan() {
		b, sig := parseAVR(sc.Text())
		if b == nil {
			continue
		}
		if string(b) != string(frames[n]) || math.Abs(dbfs(sig)+10) > 0.05 {
			t.Fatalf("line %d mismatch: %q", n, sc.Text())
		}
		ts, ok := avrTimestamp(sc.Text())
		if !ok || ts < last {
			t.Fatalf("bad timestamp in %q", sc.Text())
		}
		last = ts
		n++
	}
	if n != len(frames) {
		t.Fatalf("got %d frames", n)
	}
}

func TestTrackerDF11IID(t *testing.T) {
	tr := NewTracker()
	const icao = 0x4AB123
	// a single IID frame must not create a visible aircraft
	if tr.Ingest(EncodeDF11(icao, 5, true), -1) {
		t.Fatal("single IID frame verified")
	}
	if ac, _ := tr.Snapshot(); len(ac) != 0 {
		t.Fatal("unverified track visible")
	}
	// address/parity frames for an unverified address are not accepted
	if tr.Ingest(EncodeDF5(icao, "1234"), -1) {
		t.Fatal("DF5 accepted for unverified track")
	}
	// a second IID frame verifies
	if !tr.Ingest(EncodeDF11(icao, 7, true), -1) {
		t.Fatal("second IID frame not verified")
	}
	if !tr.Ingest(EncodeDF5(icao, "7700"), 0.05) {
		t.Fatal("DF5 rejected for verified track")
	}
	ac, _ := tr.Snapshot()
	if len(ac) != 1 || ac[0].Squawk != "7700" || ac[0].RSSI == nil || math.Abs(*ac[0].RSSI+13) > 0.1 {
		t.Fatalf("%+v", ac)
	}
	ss := tr.Session()
	if ss.Unique != 1 || ss.Received != 4 || ss.Valid != 2 {
		t.Fatalf("%+v", ss)
	}
}

func TestTrackerCorrectedNeedsTwo(t *testing.T) {
	tr := NewTracker()
	f := EncodeIdent(0x4AB125, "A3", "SAS1")
	f[6] ^= 0x04
	if tr.Ingest(append([]byte(nil), f...), -1) {
		t.Fatal("single corrected frame verified")
	}
	if !tr.Ingest(append([]byte(nil), f...), -1) {
		t.Fatal("second corrected frame not verified")
	}
	if ss := tr.Session(); ss.Fixed != 1 {
		t.Fatalf("fixed %d", ss.Fixed)
	}
}

func TestTrackerRangeStats(t *testing.T) {
	tr := NewTracker()
	tr.SetReceiver(59.65, 17.92, true)
	const icao = 0x4AB124
	// aircraft 1 degree north (~60 nm, bearing 0)
	for i := 0; i < 4; i++ {
		lat := 60.65 + float64(i)*0.001
		tr.Ingest(EncodeAirbornePos(icao, lat, 17.92, 30000, i%2 == 1), -1)
	}
	ss := tr.Session()
	if math.Abs(ss.MaxRangeNM-60) > 1 || ss.RangeByBearing[0] < 59 {
		t.Fatalf("%+v", ss)
	}
	if r := tr.TakeBucketRange(); r < 59 {
		t.Fatalf("bucket %v", r)
	}
	if r := tr.TakeBucketRange(); r != 0 {
		t.Fatalf("bucket not reset %v", r)
	}
}

func TestHistoryAggregate(t *testing.T) {
	var h history
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i < 18; i++ { // 3 minutes of 10 s points
		sig := -20.0
		h.add(HistPoint{T: base + int64(i)*10000, Rate: float64(i), Aircraft: i, SignalDBFS: &sig})
	}
	m := h.minutes()
	if len(m) != 3 || m[0].T != base || m[0].Rate != 2.5 || m[0].Aircraft != 5 || *m[0].SignalDBFS != -20 {
		t.Fatalf("%+v", m)
	}
	if f := h.tenSec(); len(f) != 18 || f[17].Rate != 17 {
		t.Fatalf("fine %d", len(f))
	}
}
