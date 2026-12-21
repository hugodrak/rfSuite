package acdb

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestLookups(t *testing.T) {
	dir := t.TempDir()
	f, _ := os.Create(filepath.Join(dir, "aircraft.csv.gz"))
	gz := gzip.NewWriter(f)
	gz.Write([]byte("000001;;;10;;;Miscode;\n4AC9C7;SE-RNG;GLEX;0001;BOMBARDIER BD-700 Global 6000/6500;;;\nAE07D1;05-5143;C17;1000;BOEING C-17A Globemaster III;;;\n"))
	gz.Close()
	f.Close()
	d := New(dir)
	if err := d.Load(); err != nil {
		t.Fatal(err)
	}
	a, ok := d.LookupAircraft(0x4AC9C7)
	if !ok || a.Reg != "SE-RNG" || a.Type != "GLEX" || a.Military {
		t.Fatalf("%+v", a)
	}
	if a, _ := d.LookupAircraft(0xAE07D1); !a.Military {
		t.Fatal("mil flag")
	}
	if _, ok := d.LookupAircraft(0x000001); ok {
		t.Fatal("empty record should be skipped")
	}
	if al, ok := d.LookupAirline("SAS1417"); !ok || al.Country != "Sweden" {
		t.Fatalf("%+v", al)
	}
	if _, ok := d.LookupAirline("SERNG"); ok {
		t.Fatal("registration matched as airline")
	}
}
