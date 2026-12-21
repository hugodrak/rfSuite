package wmbus

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// Test vectors are small telegrams copied from the wmbusmeters project
// (GPL-3.0, https://github.com/wmbusmeters/wmbusmeters): its
// simulations/simulation_t1.txt, simulations/simulation_dll_crcs.txt and
// tests/test_t1_meters.sh (which lists the published test key of the
// fhkvdataiv meter). Expected values are those of the wmbusmeters JSON
// output next to each telegram.

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := DecodeHex(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func find(vals []Value, name string, storage int) (Value, bool) {
	for _, v := range vals {
		if v.Name == name && v.Storage == storage && v.Function == "" && v.Tariff == 0 {
			return v, true
		}
	}
	return Value{}, false
}

func TestManufacturer(t *testing.T) {
	for _, c := range []struct {
		m    uint16
		want string
	}{{0x4DEE, "SON"}, {0x2C2D, "KAM"}, {0x3033, "LAS"}, {0x4CAE, "SEN"}, {0x5068, "TCH"}} {
		if got := ManufacturerCode(c.m); got != c.want {
			t.Errorf("ManufacturerCode(%04x) = %s, want %s", c.m, got, c.want)
		}
	}
}

// simulation_dll_crcs.txt: Sontex telegram with its format A DLL CRCs.
func TestFormatACRC(t *testing.T) {
	b := mustHex(t, "3444EE4D813929271608|811D|7A51000000|046D1912A62B036E000000|5170426CE1F1436E00000002FF2C00000259D6D0D4090265FC0902FD66A00044C4")
	f, err := ParseWithCRC(b)
	if err != nil {
		t.Fatal(err)
	}
	if f.Format != "A" || f.Manufacturer != "SON" || f.ID != "27293981" || f.Type != 0x08 || f.CI != 0x7A {
		t.Fatalf("header: %+v", f)
	}
	if int(f.L)+1 != len(f.Raw) {
		t.Fatalf("L %d, raw %d", f.L, len(f.Raw))
	}
	b[20] ^= 1
	if _, err := ParseWithCRC(b); err == nil {
		t.Fatal("corrupted telegram accepted")
	}
}

func TestFormatBRoundTrip(t *testing.T) {
	raw := mustHex(t, "1844AE4C4455223368077A55000000041389E20100023B0000")
	// build format B: L counts every byte after L including the CRC
	b := append([]byte{}, raw...)
	b[0] = byte(len(raw) - 1 + 2)
	c := CRC(b)
	b = append(b, byte(c>>8), byte(c))
	f, err := ParseWithCRC(b)
	if err != nil {
		t.Fatal(err)
	}
	if f.Format != "B" || !bytes.Equal(f.Raw, raw) || f.ID != "33225544" {
		t.Fatalf("format B: %+v % x", f, f.Raw)
	}
}

// simulation_t1.txt: iPerl water meter, not encrypted (total_m3 123.529).
func TestUnencryptedWater(t *testing.T) {
	f, err := ParseHex("1844AE4C4455223368077A55000000_041389E20100023B0000")
	if err != nil {
		t.Fatal(err)
	}
	if f.Manufacturer != "SEN" || f.ID != "33225544" || f.TypeText != "water" || f.Version != 0x68 {
		t.Fatalf("header: %+v", f)
	}
	hdr := Decode(f, nil, false)
	if hdr.Encrypted || len(hdr.Values) != 0 || hdr.Mode != 0 {
		t.Fatalf("header-only decode exposed payload: %+v", hdr)
	}
	m := Decode(f, nil, true)
	v, ok := find(m.Values, "volume", 0)
	if !ok || v.Value.(float64) != 123.529 || v.Unit != "m³" {
		t.Fatalf("volume: %+v", m.Values)
	}
	if fl, ok := find(m.Values, "volume_flow", 0); !ok || fl.Value.(float64) != 0 {
		t.Fatalf("flow: %+v", m.Values)
	}
}

// simulation_t1.txt: Lansen temperature/humidity sensor (already
// decrypted telegram; the config word still says mode 5).
func TestRecordsLansen(t *testing.T) {
	f, err := ParseHex("2e44333003020100071b7a634820252f2f0265840842658308820165950802fb1aae0142fb1aae018201fb1aa9012f")
	if err != nil {
		t.Fatal(err)
	}
	if f.Manufacturer != "LAS" || f.ID != "00010203" || f.TypeText != "room sensor" {
		t.Fatalf("header: %+v", f)
	}
	tp, err := ParseTransport(f)
	if err != nil || tp.Mode != 5 || !tp.Encrypted {
		t.Fatalf("transport: %+v %v", tp, err)
	}
	vals, err := DecodeRecords(tp.body)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		storage int
		want    float64
	}{
		{"external_temperature", 0, 21.8}, {"external_temperature", 1, 21.79}, {"external_temperature", 2, 21.97},
		{"relative_humidity", 0, 43}, {"relative_humidity", 1, 43}, {"relative_humidity", 2, 42.5},
	} {
		v, ok := find(vals, c.name, c.storage)
		if !ok || v.Value.(float64) != c.want {
			t.Errorf("%s[%d] = %+v, want %v", c.name, c.storage, v, c.want)
		}
	}
}

// simulation_t1.txt: Apator amiplus electricity meter (decrypted
// telegram): BCD energy, power and a type I date/time.
func TestRecordsElectricity(t *testing.T) {
	body := mustHex(t, "2F2F0E035040691500000B2B300300066D00790C7423400C78371204860BABC8FC100000000E833C8074000000000BAB3C0000000AFDC9FC0136022F2F2F2F2F")
	vals, err := DecodeRecords(body)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := find(vals, "energy", 0); !ok || v.Value.(float64) != 15694.05 || v.Unit != "kWh" {
		t.Errorf("energy: %+v", v)
	}
	if v, ok := find(vals, "power", 0); !ok || v.Value.(float64) != 330 || v.Unit != "W" {
		t.Errorf("power: %+v", v)
	}
	if v, ok := find(vals, "datetime", 0); !ok || v.Value != "2019-03-20 12:57:00" {
		t.Errorf("datetime: %+v", v)
	}
	if v, ok := find(vals, "fabrication_no", 0); !ok || v.Value.(float64) != 86041237 {
		t.Errorf("fabrication_no: %+v", v)
	}
	if v, ok := find(vals, "voltage", 0); !ok || v.Value.(float64) != 236 {
		t.Errorf("voltage: %+v (%+v)", v, vals)
	}
}

// simulation_t1.txt + tests/test_t1_meters.sh: Techem FHKV data IV heat
// cost allocator, mode 5 encrypted, key FCF41938F63432975B52505F547FCEDF.
const fhkvTelegram = "4E4468507620541494087AAD004005089D86B62A329B3439873999738F82461ABDE3C7AC78692B363F3B41EB68607F9C9160F550769B065B6EA00A2E44346E29FF5DC5CB86283C69324AD33D137F6F"

func TestMode5Decrypt(t *testing.T) {
	f, err := ParseHex(fhkvTelegram)
	if err != nil {
		t.Fatal(err)
	}
	if f.Manufacturer != "TCH" || f.ID != "14542076" || f.Type != 0x08 {
		t.Fatalf("header: %+v", f)
	}
	hdr := Decode(f, nil, true)
	if !hdr.Encrypted || hdr.Decrypted || hdr.Mode != 5 || len(hdr.Values) != 0 || hdr.Access != 0xAD {
		t.Fatalf("no-key decode: %+v", hdr)
	}
	key, _ := hex.DecodeString("FCF41938F63432975B52505F547FCEDF")
	m := Decode(f, key, true)
	if !m.Decrypted || m.Error != "" {
		t.Fatalf("decrypt: %+v", m)
	}
	if v, ok := find(m.Values, "hca_units", 0); !ok || v.Value.(float64) != 2 {
		t.Errorf("hca: %+v", m.Values)
	}
	if v, ok := find(m.Values, "hca_units", 1); !ok || v.Value.(float64) != 25 {
		t.Errorf("hca at set date: %+v", m.Values)
	}
	if v, ok := find(m.Values, "date", 1); !ok || v.Value != "2020-12-31" {
		t.Errorf("set date: %+v", m.Values)
	}
	if v, ok := find(m.Values, "date", 8); !ok || v.Value != "2019-10-31" {
		t.Errorf("set date 8: %+v", m.Values)
	}
	// payload=false must not decrypt even with a key
	if m := Decode(f, key, false); m.Decrypted || len(m.Values) != 0 {
		t.Fatalf("payload=false decrypted: %+v", m)
	}
	bad := append([]byte{}, key...)
	bad[0] ^= 0xFF
	if m := Decode(f, bad, true); m.Decrypted || m.Error == "" || len(m.Values) != 0 {
		t.Fatalf("wrong key accepted: %+v", m)
	}
}

func TestEncrypt5RoundTrip(t *testing.T) {
	f, _ := ParseHex(fhkvTelegram)
	key, _ := hex.DecodeString("FCF41938F63432975B52505F547FCEDF")
	tp, _ := ParseTransport(f)
	plain, err := tp.Decrypt(key)
	if err != nil {
		t.Fatal(err)
	}
	enc, n, err := Encrypt5(key, f.addr(), tp.Access, plain[:tp.EncBlocks*16])
	if err != nil || n != tp.EncBlocks || !bytes.Equal(enc, tp.body[:n*16]) {
		t.Fatalf("Encrypt5 mismatch: %v %d", err, n)
	}
}

func TestDates(t *testing.T) {
	if s := dateG([]byte{0xBF, 0x2C}); s != "2021-12-31" {
		t.Errorf("dateG = %s", s)
	}
	if s := dateF([]byte{0x2A, 0x0D, 0x9F, 0x2C}); s != "2020-12-31 13:42" {
		t.Errorf("dateF = %s", s)
	}
}

func TestTruncatedRecords(t *testing.T) {
	for _, s := range []string{"04", "0413", "041389", "8C", "0DFD0C05", "02FD"} {
		b, _ := hex.DecodeString(s)
		if _, err := DecodeRecords(b); err == nil {
			t.Errorf("%s: no error", s)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(mustHexF(fhkvTelegram))
	f.Add(mustHexF("2e44333003020100071b7a634820252f2f0265840842658308820165950802fb1aae0142fb1aae018201fb1aa9012f"))
	key, _ := hex.DecodeString("FCF41938F63432975B52505F547FCEDF")
	f.Fuzz(func(t *testing.T, b []byte) {
		if fr, err := ParseNoCRC(b); err == nil {
			Decode(fr, key, true)
		}
		ParseWithCRC(b)
		DecodeRecords(b)
	})
}

func mustHexF(s string) []byte { b, _ := DecodeHex(s); return b }
