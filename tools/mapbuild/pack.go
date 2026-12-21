package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"sort"
)

// Pack format (little endian), one file per data level:
//
//	"RFM1" u8 level, u8 log2(extent), u16 buffer, u32 ntiles
//	ntiles x { u32 x, u32 y, u32 offset, u32 length }  sorted by (y, x)
//	tile blobs
//
// Every tile inside the pack's coverage has an index entry; length 0 means
// "covered, nothing to draw" (open sea). A missing entry means "not covered
// at this level", and the client falls back to a coarser level.
//
// Tile blob: a sequence of layers until the end of the blob:
//
//	u8 class, uvarint ngeoms, per geom: uvarint npts, then npts deltas
//
// Deltas are zigzag varints relative to the previous vertex (the cursor runs
// across geoms and layers, starting at 0,0). Polygon classes carry the
// "hidden edge" flag in the low bit of dx: zz(dx)<<1 | hidden.

const (
	clsLand = iota
	clsUrban
	clsWater
	clsRiver
	clsRail
	clsRoadMinor
	clsRoadMajor
	clsRoadMotorway
	clsBorder
	nClasses
)

func isPoly(c int) bool { return c == clsLand || c == clsUrban || c == clsWater }

type ipt struct {
	X, Y int32
	H    bool
}

type tileKey struct{ X, Y uint32 }

type tileData struct {
	geoms [nClasses][][]ipt
}

type pack struct {
	level  int
	extent int
	buffer int
	tiles  map[tileKey]*tileData
	cover  map[tileKey]bool
	filter func(x, y int) bool // optional: which tiles the current source may write
}

func newPack(level, extentLog2, buffer int) *pack {
	return &pack{level: level, extent: 1 << extentLog2, buffer: buffer,
		tiles: map[tileKey]*tileData{}, cover: map[tileKey]bool{}}
}

func (p *pack) world() float64 { return float64(int(1)<<p.level) * float64(p.extent) }

// add tiles one projected (and simplified) geometry into the pack.
func (p *pack) add(cls int, g []vtx) {
	if len(g) < 2 {
		return
	}
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, v := range g {
		minX, maxX = math.Min(minX, v.X), math.Max(maxX, v.X)
		minY, maxY = math.Min(minY, v.Y), math.Max(maxY, v.Y)
	}
	p.down(cls, g, 0, 0, 0, [4]float64{minX, minY, maxX, maxY})
}

// down recursively clips g into the quadtree until the pack level.
func (p *pack) down(cls int, g []vtx, z, x, y int, bb [4]float64) {
	size := float64(p.extent) * float64(int(1)<<(p.level-z))
	b := float64(p.buffer)
	r := rect{float64(x)*size - b, float64(y)*size - b, float64(x+1)*size + b, float64(y+1)*size + b}
	if bb[2] < r.x0 || bb[0] > r.x1 || bb[3] < r.y0 || bb[1] > r.y1 {
		return
	}
	inside := bb[0] >= r.x0 && bb[2] <= r.x1 && bb[1] >= r.y0 && bb[3] <= r.y1
	var parts [][]vtx
	if inside {
		parts = [][]vtx{g}
	} else if isPoly(cls) {
		if c := clipRing(g, r); len(c) >= 3 {
			parts = [][]vtx{c}
		}
	} else {
		parts = clipLine(g, r)
	}
	for _, part := range parts {
		if z == p.level {
			if p.filter == nil || p.filter(x, y) {
				p.emit(cls, part, x, y, size)
			}
			continue
		}
		pb := bb
		if !inside {
			pb = [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
			for _, v := range part {
				pb[0], pb[2] = math.Min(pb[0], v.X), math.Max(pb[2], v.X)
				pb[1], pb[3] = math.Min(pb[1], v.Y), math.Max(pb[3], v.Y)
			}
		}
		for i := 0; i < 4; i++ {
			p.down(cls, part, z+1, 2*x+i%2, 2*y+i/2, pb)
		}
	}
}

func (p *pack) emit(cls int, g []vtx, x, y int, size float64) {
	ox, oy := float64(x)*size, float64(y)*size
	out := make([]ipt, 0, len(g))
	for _, v := range g {
		q := ipt{int32(math.Round(v.X - ox)), int32(math.Round(v.Y - oy)), v.H}
		if len(out) > 0 && out[len(out)-1].X == q.X && out[len(out)-1].Y == q.Y {
			continue // zero-length edge
		}
		out = append(out, q)
	}
	if isPoly(cls) {
		if len(out) > 1 && out[0].X == out[len(out)-1].X && out[0].Y == out[len(out)-1].Y {
			out[0].H = out[len(out)-1].H
			out = out[:len(out)-1]
		}
		if len(out) < 3 {
			return
		}
	} else if len(out) < 2 {
		return
	}
	k := tileKey{uint32(x), uint32(y)}
	t := p.tiles[k]
	if t == nil {
		t = &tileData{}
		p.tiles[k] = t
	}
	t.geoms[cls] = append(t.geoms[cls], out)
}

func zz(v int32) uint64 { return uint64(uint32((v << 1) ^ (v >> 31))) }

// classBytes tallies encoded bytes per class (build statistics).
var classBytes [nClasses]int

func encodeTile(t *tileData) []byte {
	var b bytes.Buffer
	var tmp [binary.MaxVarintLen64]byte
	uv := func(v uint64) { b.Write(tmp[:binary.PutUvarint(tmp[:], v)]) }
	var cx, cy int32
	for cls := 0; cls < nClasses; cls++ {
		gs := t.geoms[cls]
		if len(gs) == 0 {
			continue
		}
		start := b.Len()
		b.WriteByte(byte(cls))
		uv(uint64(len(gs)))
		poly := isPoly(cls)
		for _, g := range gs {
			uv(uint64(len(g)))
			for _, v := range g {
				dx := zz(v.X - cx)
				if poly {
					dx <<= 1
					if v.H {
						dx |= 1
					}
				}
				uv(dx)
				uv(zz(v.Y - cy))
				cx, cy = v.X, v.Y
			}
		}
		classBytes[cls] += b.Len() - start
	}
	return b.Bytes()
}

func (p *pack) encode() []byte {
	keys := map[tileKey]bool{}
	for k := range p.cover {
		keys[k] = true
	}
	for k := range p.tiles {
		keys[k] = true
	}
	ks := make([]tileKey, 0, len(keys))
	for k := range keys {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool {
		if ks[i].Y != ks[j].Y {
			return ks[i].Y < ks[j].Y
		}
		return ks[i].X < ks[j].X
	})
	var body bytes.Buffer
	idx := make([]byte, 16*len(ks))
	le := binary.LittleEndian
	base := 12 + len(idx)
	for i, k := range ks {
		var blob []byte
		if t := p.tiles[k]; t != nil {
			blob = encodeTile(t)
		}
		le.PutUint32(idx[16*i:], k.X)
		le.PutUint32(idx[16*i+4:], k.Y)
		le.PutUint32(idx[16*i+8:], uint32(base+body.Len()))
		le.PutUint32(idx[16*i+12:], uint32(len(blob)))
		body.Write(blob)
	}
	var out bytes.Buffer
	out.WriteString("RFM1")
	el := 0
	for 1<<el < p.extent {
		el++
	}
	out.Write([]byte{byte(p.level), byte(el)})
	var u16 [2]byte
	le.PutUint16(u16[:], uint16(p.buffer))
	out.Write(u16[:])
	var u32 [4]byte
	le.PutUint32(u32[:], uint32(len(ks)))
	out.Write(u32[:])
	out.Write(idx)
	out.Write(body.Bytes())
	return out.Bytes()
}
