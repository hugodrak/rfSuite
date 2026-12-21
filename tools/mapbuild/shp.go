package main

import (
	"archive/zip"
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strings"
)

// Minimal ESRI shapefile reader (point, polyline, polygon; Z/M variants are
// read as 2D) streaming .shp and .dbf members straight out of a zip archive.

type pt struct{ X, Y float64 }

type shpRec struct {
	Type  int        // 1 point, 3 line, 5 polygon
	Box   [4]float64 // minx, miny, maxx, maxy
	Parts [][]pt
	Attr  map[string]string
}

type bbox struct{ MinX, MinY, MaxX, MaxY float64 }

func (b bbox) hits(o [4]float64) bool {
	return !(o[2] < b.MinX || o[0] > b.MaxX || o[3] < b.MinY || o[1] > b.MaxY)
}

func (b bbox) contains(x, y float64) bool {
	return x >= b.MinX && x <= b.MaxX && y >= b.MinY && y <= b.MaxY
}

// readShp calls fn for each record of the layer named base (e.g.
// "gis_osm_roads_free_1") inside the zip whose box hits clip. Only the dbf
// columns listed in cols are decoded.
func readShp(zipPath, base string, clip bbox, cols []string, fn func(*shpRec)) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	var shpF, dbfF *zip.File
	for _, f := range zr.File {
		n := f.Name
		if i := strings.LastIndex(n, "/"); i >= 0 {
			n = n[i+1:]
		}
		switch strings.ToLower(n) {
		case strings.ToLower(base) + ".shp":
			shpF = f
		case strings.ToLower(base) + ".dbf":
			dbfF = f
		}
	}
	if shpF == nil || dbfF == nil {
		return fmt.Errorf("%s: layer %s not found", zipPath, base)
	}
	sr, err := shpF.Open()
	if err != nil {
		return err
	}
	defer sr.Close()
	dr, err := dbfF.Open()
	if err != nil {
		return err
	}
	defer dr.Close()
	shp := bufio.NewReaderSize(sr, 1<<20)
	dbf, err := newDBF(bufio.NewReaderSize(dr, 1<<20), cols)
	if err != nil {
		return err
	}
	hdr := make([]byte, 100)
	if _, err := io.ReadFull(shp, hdr); err != nil {
		return err
	}
	if binary.BigEndian.Uint32(hdr) != 9994 {
		return fmt.Errorf("%s: not a shapefile", base)
	}
	rh := make([]byte, 8)
	var buf []byte
	for {
		if _, err := io.ReadFull(shp, rh); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint32(rh[4:])) * 2
		if n > 1<<30 {
			return fmt.Errorf("%s: record too large", base)
		}
		if cap(buf) < n {
			buf = make([]byte, n)
		}
		buf = buf[:n]
		if _, err := io.ReadFull(shp, buf); err != nil {
			return err
		}
		attr, err := dbf.next()
		if err != nil {
			return err
		}
		rec, ok := parseShpRecord(buf, clip)
		if !ok {
			continue
		}
		rec.Attr = attr
		fn(rec)
	}
}

func parseShpRecord(b []byte, clip bbox) (*shpRec, bool) {
	if len(b) < 4 {
		return nil, false
	}
	le := binary.LittleEndian
	f := func(o int) float64 { return math.Float64frombits(le.Uint64(b[o:])) }
	t := int(le.Uint32(b))
	switch t {
	case 1, 11, 21:
		if len(b) < 20 {
			return nil, false
		}
		x, y := f(4), f(12)
		if !clip.contains(x, y) {
			return nil, false
		}
		return &shpRec{Type: 1, Box: [4]float64{x, y, x, y}, Parts: [][]pt{{{x, y}}}}, true
	case 3, 13, 23, 5, 15, 25:
		if len(b) < 44 {
			return nil, false
		}
		r := &shpRec{Type: 3}
		if t%10 == 5 {
			r.Type = 5
		}
		r.Box = [4]float64{f(4), f(12), f(20), f(28)}
		if !clip.hits(r.Box) {
			return nil, false
		}
		np, nn := int(le.Uint32(b[36:])), int(le.Uint32(b[40:]))
		po := 44
		co := po + 4*np
		if np <= 0 || nn <= 0 || co+16*nn > len(b) {
			return nil, false
		}
		for i := 0; i < np; i++ {
			s := int(le.Uint32(b[po+4*i:]))
			e := nn
			if i+1 < np {
				e = int(le.Uint32(b[po+4*i+4:]))
			}
			if s < 0 || e > nn || s >= e {
				continue
			}
			part := make([]pt, e-s)
			for j := range part {
				o := co + 16*(s+j)
				part[j] = pt{f(o), f(o + 8)}
			}
			r.Parts = append(r.Parts, part)
		}
		return r, len(r.Parts) > 0
	}
	return nil, false
}

type dbfField struct {
	name   string
	off, n int
	want   bool
}

type dbfReader struct {
	r      *bufio.Reader
	recLen int
	fields []dbfField
	buf    []byte
}

func newDBF(r *bufio.Reader, cols []string) (*dbfReader, error) {
	h := make([]byte, 32)
	if _, err := io.ReadFull(r, h); err != nil {
		return nil, err
	}
	hdrLen := int(binary.LittleEndian.Uint16(h[8:]))
	recLen := int(binary.LittleEndian.Uint16(h[10:]))
	rest := make([]byte, hdrLen-32)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, c := range cols {
		want[strings.ToLower(c)] = true
	}
	d := &dbfReader{r: r, recLen: recLen, buf: make([]byte, recLen)}
	off := 1 // deletion flag
	for i := 0; i+32 <= len(rest) && rest[i] != 0x0d; i += 32 {
		fd := rest[i : i+32]
		name := strings.ToLower(strings.TrimRight(string(fd[:11]), "\x00 "))
		n := int(fd[16])
		d.fields = append(d.fields, dbfField{name: name, off: off, n: n, want: want[name]})
		off += n
	}
	return d, nil
}

func (d *dbfReader) next() (map[string]string, error) {
	if _, err := io.ReadFull(d.r, d.buf); err != nil {
		return nil, err
	}
	m := make(map[string]string, 4)
	for _, f := range d.fields {
		if f.want && f.off+f.n <= len(d.buf) {
			m[f.name] = strings.TrimSpace(string(d.buf[f.off : f.off+f.n]))
		}
	}
	return m, nil
}
