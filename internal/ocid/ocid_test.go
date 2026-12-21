package ocid

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func names(m int) string { return map[int]string{1: "Telia", 2: "3", 7: "Tele2"}[m] }

func TestParseAndQuery(t *testing.T) {
	recs := Fixture()
	for _, header := range []bool{true, false} {
		got, err := Parse(bytes.NewReader(FixtureCSV(recs, header)))
		if err != nil || len(got) != len(recs) {
			t.Fatalf("parse header=%v: %d recs, %v", header, len(got), err)
		}
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, FileName), FixtureCSV(recs, false), 0o644)
	d := New(dir, func() bool { return false }, func() string { return "" })
	if st := d.Status(); st.Present {
		t.Fatal("present before load")
	}
	if err := d.Load(); err != nil {
		t.Fatal(err)
	}
	st := d.Status()
	if !st.Present || st.Synthetic || st.Records != len(recs) || st.Updated == nil {
		t.Fatalf("status %+v", st)
	}
	sites, total, err := d.Sites(59.0, 17.5, 59.7, 18.6, Filter{}, 10, names)
	if err != nil || len(sites) != 10 || total < 30 {
		t.Fatalf("sites %d/%d %v", len(sites), total, err)
	}
	for i := 1; i < len(sites); i++ {
		if sites[i].Samples > sites[i-1].Samples {
			t.Fatal("sites not sorted by samples")
		}
	}
	cells := 0
	for _, s := range sites {
		cells += s.Cells
		n := 0
		for _, c := range s.Radios {
			n += c
		}
		if n != s.Cells || len(s.Operators) == 0 {
			t.Fatalf("site %+v", s)
		}
	}
	lte, _, _ := d.Cells(59.0, 17.5, 59.7, 18.6, Filter{Radios: map[uint8]bool{RadioLTE: true}, MNCs: map[int]bool{1: true}}, 0, names)
	for _, c := range lte {
		if c.Radio != "LTE" || c.MNC != 1 || c.Operator != "Telia" {
			t.Fatalf("filter: %+v", c)
		}
	}
	near, err := d.Near(59.3293, 18.0686, Filter{}, 5, 50, names)
	if err != nil || len(near) != 5 {
		t.Fatalf("near %d %v", len(near), err)
	}
	for i := 1; i < len(near); i++ {
		if *near[i].DistanceM < *near[i-1].DistanceM {
			t.Fatal("near not sorted")
		}
	}
}

func TestSyntheticFallback(t *testing.T) {
	d := New(t.TempDir(), func() bool { return true }, func() string { return "" })
	st := d.Status()
	if !st.Present || !st.Synthetic || !strings.Contains(st.Source, "synthetic") {
		t.Fatalf("status %+v", st)
	}
}

func TestUpdateNeverLeaksToken(t *testing.T) {
	const tok = "pk.SECRET123"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != tok {
			http.Error(w, "INVALID_TOKEN "+r.URL.Query().Get("token"), 403)
			return
		}
		if r.URL.Query().Get("file") == "bad" {
			w.Write([]byte("RATE_LIMITED " + tok))
			return
		}
		w.Write(FixtureCSV(Fixture()[:50], false))
	}))
	defer srv.Close()
	dir := t.TempDir()
	d := New(dir, nil, func() string { return tok })
	if err := d.download(srv.URL + "/?file=bad&token=" + tok); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("bad download: %v", err)
	}
	if err := d.download("http://127.0.0.1:1/x?token=" + tok); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("connection error leaks token: %v", err)
	}
	if err := d.download(srv.URL + "/?file=240.csv.gz&token=" + tok); err != nil {
		t.Fatal(err)
	}
	if err := d.Load(); err != nil || d.Status().Records != 50 {
		t.Fatalf("load %v %+v", err, d.Status())
	}
	d2 := New(dir, nil, func() string { return "" })
	if err := d2.Update(); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("update without token: %v", err)
	}
}
