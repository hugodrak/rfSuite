package ais

import (
	"bufio"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func decodeLines(t *testing.T, lines ...string) Msg {
	t.Helper()
	a := NewAssembler()
	var got *Msg
	for _, l := range lines {
		if _, err := a.Line(l, func(f *Frame) {
			m, err := Decode(f.Data, f.Bits)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			got = &m
		}); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
	}
	if got == nil {
		t.Fatalf("no message from %q", lines)
	}
	return *got
}

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

// Real-world sentences (widely used decoder test vectors).
func TestDecodeRealType1(t *testing.T) {
	m := decodeLines(t, "!AIVDM,1,1,,B,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5C")
	if m.Type != 1 || m.MMSI != 477553000 || m.Nav != 5 {
		t.Fatalf("got %+v", m)
	}
	if !m.HasPos || !near(m.Lat, 47.582833, 1e-5) || !near(m.Lon, -122.345832, 1e-5) {
		t.Errorf("pos %v %v %v", m.HasPos, m.Lat, m.Lon)
	}
	if !m.HasSOG || m.SOG != 0 || !m.HasCOG || m.COG != 51 || !m.HasHdg || m.Hdg != 181 {
		t.Errorf("sog/cog/hdg %+v", m)
	}
}

func TestDecodeRealType5(t *testing.T) {
	m := decodeLines(t,
		"!AIVDM,2,1,1,A,55?MbV02;H;s<HtKR20EHE:0@T4@Dn2222222216L961O5Gf0NSQEp6ClRp8,0*1C",
		"!AIVDM,2,2,1,A,88888888880,2*25")
	if m.Type != 5 || m.MMSI != 351759000 || m.IMO != 9134270 || m.Callsign != "3FOF8" ||
		m.Name != "EVER DIADEM" || m.ShipType != 70 || m.Dest != "NEW YORK" {
		t.Fatalf("got %+v", m)
	}
	if m.Bow != 225 || m.Stern != 70 || m.Port+m.Stbd != 32 || m.Draught != 12.2 || m.ETAMonth != 5 || m.ETADay != 15 {
		t.Errorf("dims/eta %+v", m)
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	nan := math.NaN()
	st := Static{MMSI: 265547250, IMO: 9212345, Callsign: "SKZQ", Name: "BALTIC QUEEN", ShipType: 60,
		Bow: 150, Stern: 62, Port: 16, Stbd: 16, ETAMonth: 6, ETADay: 14, ETAHour: 16, ETAMin: 30, Draught: 6.4,
		Dest: "STOCKHOLM", Vendor: "SRT"}
	cases := []struct {
		name  string
		w     *BitWriter
		check func(m Msg) bool
	}{
		{"type1", EncodeType1(1, Position{MMSI: 265547250, Nav: 0, ROT: -5, SOG: 12.3, COG: 92.4, Hdg: 91, Lat: 59.3255, Lon: 18.1702}),
			func(m Msg) bool {
				return m.Type == 1 && m.HasPos && near(m.Lat, 59.3255, 1e-5) && near(m.Lon, 18.1702, 1e-5) &&
					m.SOG == 12.3 && m.COG == 92.4 && m.Hdg == 91 && m.HasROT && near(m.ROT, -5, 0.5)
			}},
		{"type3-na", EncodeType1(3, Position{MMSI: 230000001, Nav: 5, ROT: nan, SOG: nan, COG: nan, Hdg: -1, Lat: nan, Lon: nan}),
			func(m Msg) bool {
				return m.Type == 3 && !m.HasPos && !m.HasSOG && !m.HasCOG && !m.HasHdg && !m.HasROT && m.Nav == 5
			}},
		{"type4", EncodeType4(2655619, 59.35, 18.1, 2026, 12, 13, 10, 0, 0),
			func(m Msg) bool { return m.Type == 4 && m.MMSI == 2655619 && near(m.Lat, 59.35, 1e-5) }},
		{"type5", EncodeType5(st),
			func(m Msg) bool {
				return m.Name == "BALTIC QUEEN" && m.Callsign == "SKZQ" && m.IMO == 9212345 && m.Dest == "STOCKHOLM" &&
					m.Draught == 6.4 && m.ETAHour == 16 && m.ETAMin == 30 && m.Bow == 150
			}},
		{"type9", EncodeType9(111265001, 300, 120, 45, 59.4, 18.6, 0),
			func(m Msg) bool { return m.Type == 9 && m.Alt == 300 && m.SOG == 120 && m.COG == 45 }},
		{"type18", EncodeType18(Position{MMSI: 265012345, SOG: 5.1, COG: 200, Hdg: -1, Lat: 59.36, Lon: 18.22}),
			func(m Msg) bool { return m.Type == 18 && m.SOG == 5.1 && !m.HasHdg && near(m.Lon, 18.22, 1e-5) }},
		{"type19", EncodeType19(Position{MMSI: 265012346, SOG: 7, COG: 10, Hdg: 12, Lat: 59.3, Lon: 18.3}, Static{Name: "SEA BREEZE", ShipType: 37, Bow: 8, Stern: 4, Port: 2, Stbd: 2}),
			func(m Msg) bool { return m.Type == 19 && m.Name == "SEA BREEZE" && m.ShipType == 37 && m.Bow == 8 }},
		{"type21", EncodeType21(992651234, 20, "VAXHOLM NORTH CARDINAL BUOY", 59.40, 18.35, true),
			func(m Msg) bool {
				return m.Type == 21 && m.AidType == 20 && m.Virtual && m.Name == "VAXHOLM NORTH CARDINAL BUOY"
			}},
		{"type24A", EncodeType24(0, st), func(m Msg) bool { return m.Type == 24 && m.PartNo == 0 && m.Name == "BALTIC QUEEN" }},
		{"type24B", EncodeType24(1, st), func(m Msg) bool {
			return m.PartNo == 1 && m.ShipType == 60 && m.Callsign == "SKZQ" && m.Bow == 150 && m.Stbd == 16
		}},
		{"type27", EncodeType27(266123456, 1, 59.4, 18.5, 10, 45),
			func(m Msg) bool {
				return m.Type == 27 && m.Nav == 1 && near(m.Lat, 59.4, 0.002) && near(m.Lon, 18.5, 0.002) && m.SOG == 10 && m.COG == 45
			}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// via NMEA, so armoring and multi-part reassembly are covered
			lines := EncodeNMEA(tc.w.B, tc.w.N, 'A', i)
			for _, l := range lines {
				if len(l) > 82 {
					t.Errorf("sentence too long (%d): %s", len(l), l)
				}
			}
			m := decodeLines(t, lines...)
			if !tc.check(m) {
				t.Errorf("bad decode: %+v\n%s", m, strings.Join(lines, "\n"))
			}
		})
	}
}

func TestNMEAChecksumAndTagBlock(t *testing.T) {
	a := NewAssembler()
	if _, err := a.Line("!AIVDM,1,1,,B,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5D", func(*Frame) {}); err == nil {
		t.Fatal("bad checksum accepted")
	}
	ts := time.UnixMilli(1765620000123)
	line := TagBlock(ts, -23.4) + "!AIVDM,1,1,,B,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5C"
	var sig float64
	got, err := a.Line(line, func(f *Frame) { sig = f.Signal })
	if err != nil || !got.Equal(ts) {
		t.Fatalf("tag block ts %v err %v", got, err)
	}
	if !near(dbfs(sig), -23.4, 0.05) {
		t.Errorf("signal %v", dbfs(sig))
	}
	// AIS-catcher style: seconds in c:, channel "1"
	s, ok, err := parseSentence(`\c:1765620000*00\!AIVDM,1,1,,1,177KQJ5000G?tO` + "`" + `K>RA1wUbN0TKH,0*2F`)
	if !ok || err != nil || s.channel != 'A' || s.ts.Unix() != 1765620000 {
		t.Errorf("seconds tag block: %+v ok=%v err=%v", s, ok, err)
	}
	if _, ok, _ := parseSentence("$GPGGA,123519,4807.038,N"); ok {
		t.Error("non-AIS sentence accepted")
	}
}

func TestMMSIInfo(t *testing.T) {
	cases := []struct {
		mmsi       uint32
		kind, cc   string
		formatting string
	}{
		{265547250, KindShip, "SE", "265547250"},
		{2655619, KindCoast, "SE", "002655619"},
		{992651234, KindAtoN, "SE", "992651234"},
		{111265001, KindSAR, "SE", "111265001"},
		{230123456, KindShip, "FI", "230123456"},
		{970012345, KindSART, "", "970012345"},
		{366999999, KindShip, "US", "366999999"},
	}
	for _, c := range cases {
		k, cc := mmsiInfo(c.mmsi)
		if k != c.kind || cc != c.cc || FormatMMSI(c.mmsi) != c.formatting {
			t.Errorf("%d: %s %s %s", c.mmsi, k, cc, FormatMMSI(c.mmsi))
		}
	}
	if len(midTable) < 280 {
		t.Errorf("MID table has %d entries", len(midTable))
	}
}

func TestTracker(t *testing.T) {
	tr := NewTracker()
	tr.SetReceiver(59.342, 18.036, true)
	now := time.Now()
	ingest := func(w *BitWriter, ch byte, at time.Time) {
		m, err := Decode(w.B, w.N)
		if err != nil {
			t.Fatal(err)
		}
		tr.Ingest(&m, ch, 0.01, at)
	}
	st := Static{MMSI: 265547250, IMO: 9212345, Callsign: "SKZQ", Name: "BALTIC QUEEN", ShipType: 60,
		Bow: 150, Stern: 62, Port: 16, Stbd: 16, ETAMonth: 6, ETADay: 14, ETAHour: 16, ETAMin: 30, Draught: 6.4, Dest: "STOCKHOLM"}
	ingest(EncodeType1(1, Position{MMSI: 265547250, SOG: 12, COG: 90, Hdg: 90, Lat: 59.33, Lon: 18.10, ROT: 0}), 'A', now)
	ingest(EncodeType5(st), 'B', now)
	ingest(EncodeType1(1, Position{MMSI: 265547250, SOG: 12, COG: 90, Hdg: 90, Lat: 59.33, Lon: 18.104, ROT: 0}), 'A', now.Add(10*time.Second))
	// implausible jump: rejected
	ingest(EncodeType1(1, Position{MMSI: 265547250, SOG: 12, COG: 90, Hdg: 90, Lat: 60.5, Lon: 20, ROT: 0}), 'A', now.Add(20*time.Second))
	ingest(EncodeType4(2655619, 59.35, 18.1, 2026, 12, 13, 10, 0, 0), 'A', now)
	ingest(EncodeType21(992651234, 20, "TEST BUOY", 59.40, 18.35, false), 'B', now)
	ingest(EncodeType18(Position{MMSI: 265012345, SOG: 5.1, COG: 200, Hdg: -1, Lat: 59.36, Lon: 18.22}), 'B', now)
	ingest(EncodeType24(0, Static{MMSI: 265012345, Name: "LILLA MY"}), 'B', now)

	vs, stats := tr.Snapshot()
	if len(vs) != 4 || stats.WithPos != 4 {
		t.Fatalf("got %d vessels (%d with pos)", len(vs), stats.WithPos)
	}
	by := map[string]Vessel{}
	for _, v := range vs {
		by[v.MMSI] = v
	}
	f := by["265547250"]
	if f.Name != "BALTIC QUEEN" || f.Class != "A" || f.Country != "SE" || *f.Length != 212 || *f.Beam != 32 ||
		f.ShipTypeText != "Passenger" || f.ETA != "06-14 16:30" || f.Dest != "STOCKHOLM" || f.Messages != 4 || f.Channel != "A" {
		t.Errorf("ferry: %+v", f)
	}
	if !near(*f.Lon, 18.104, 1e-6) {
		t.Errorf("implausible jump accepted: %v", *f.Lon)
	}
	if f.NavStatusText != "Under way using engine" || f.RSSI == nil || *f.RSSI != -20 || f.DistNM == nil {
		t.Errorf("ferry extras: %+v", f)
	}
	if b := by["002655619"]; b.Class != "base" || b.Kind != KindCoast {
		t.Errorf("base: %+v", b)
	}
	if a := by["992651234"]; a.Class != "aton" || a.Name != "TEST BUOY" || a.AidTypeText != "Cardinal mark N" {
		t.Errorf("aton: %+v", a)
	}
	if b := by["265012345"]; b.Class != "B" || b.Name != "LILLA MY" || b.Hdg != nil {
		t.Errorf("class B: %+v", b)
	}
	if tr := tr.Trail("265547250"); len(tr) != 2 {
		t.Errorf("trail %v", tr)
	}
	ss := tr.Session()
	if ss.Unique != 4 || ss.MaxRangeNM <= 0 {
		t.Errorf("session %+v", ss)
	}
}

func TestRecordReplayRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rec.nmea")
	r, err := openRecorder(path)
	if err != nil {
		t.Fatal(err)
	}
	pl := testPayloads()
	now := time.Now()
	for i, p := range pl {
		r.write(&Frame{Data: p, Bits: len(p) * 8, Channel: 'A' + byte(i%2), Signal: 0.01}, now.Add(time.Duration(i)*time.Second))
	}
	r.close()
	fh, _ := os.Open(path)
	defer fh.Close()
	a := NewAssembler()
	sc := bufio.NewScanner(fh)
	n := 0
	for sc.Scan() {
		_, err := a.Line(sc.Text(), func(f *Frame) {
			if string(f.Data[:len(pl[n])]) != string(pl[n]) || f.Channel != 'A'+byte(n%2) || !near(dbfs(f.Signal), -20, 0.05) {
				t.Errorf("frame %d mismatch", n)
			}
			n++
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n != len(pl) {
		t.Fatalf("replayed %d of %d", n, len(pl))
	}
}

func TestSampleFileDecodes(t *testing.T) {
	f, err := os.Open("../../../testdata/ais-sample.nmea")
	if err != nil {
		t.Skip("no sample file")
	}
	defer f.Close()
	a := NewAssembler()
	tr := NewTracker()
	sc := bufio.NewScanner(f)
	var n, bad int
	for sc.Scan() {
		if _, err := a.Line(sc.Text(), func(fr *Frame) {
			m, err := Decode(fr.Data, fr.Bits)
			if err != nil {
				bad++
				return
			}
			n++
			tr.Ingest(&m, fr.Channel, fr.Signal, time.Now())
		}); err != nil {
			bad++
		}
	}
	vs, _ := tr.Snapshot()
	if bad > 0 || n < 100 || len(vs) < 25 {
		t.Errorf("sample: %d msgs, %d bad, %d vessels", n, bad, len(vs))
	}
}
