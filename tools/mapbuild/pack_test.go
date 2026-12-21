package main

import (
	"encoding/binary"
	"testing"
)

// A square straddling the tile edge is clipped, the cut edge is hidden, and
// the tile blob decodes back to the same vertices (as the JS client does).
func TestClipEncodeRoundTrip(t *testing.T) {
	p := newPack(1, 8, 0) // extent 256, world 512 units, 2x2 tiles
	sq := []vtx{{X: 200, Y: 10}, {X: 300, Y: 10}, {X: 300, Y: 60}, {X: 200, Y: 60}, {X: 200, Y: 10}}
	p.add(clsWater, sq)
	p.add(clsRoadMajor, []vtx{{X: 10, Y: 100}, {X: 500, Y: 100}})

	left := p.tiles[tileKey{0, 0}]
	if left == nil || len(left.geoms[clsWater]) != 1 || len(left.geoms[clsRoadMajor]) != 1 {
		t.Fatalf("left tile missing geometry: %+v", left)
	}
	ring := left.geoms[clsWater][0]
	hidden := 0
	for _, v := range ring {
		if v.X > 256 {
			t.Fatalf("vertex outside tile: %+v", v)
		}
		if v.H {
			hidden++
			if v.X != 256 {
				t.Fatalf("hidden edge not on the cut: %+v", v)
			}
		}
	}
	if hidden != 1 || len(ring) != 4 {
		t.Fatalf("want 4 vertices with 1 hidden edge, got %+v", ring)
	}

	// decode the blob
	b := encodeTile(left)
	i := 0
	uv := func() uint64 { v, n := binary.Uvarint(b[i:]); i += n; return v }
	unzz := func(v uint64) int32 { return int32(v>>1) ^ -int32(v&1) }
	var cx, cy int32
	var got [nClasses][][]ipt
	for i < len(b) {
		cls := int(b[i])
		i++
		for g := uv(); g > 0; g-- {
			var geom []ipt
			for n := uv(); n > 0; n-- {
				dx := uv()
				h := false
				if isPoly(cls) {
					h, dx = dx&1 == 1, dx>>1
				}
				cx += unzz(dx)
				cy += unzz(uv())
				geom = append(geom, ipt{cx, cy, h})
			}
			got[cls] = append(got[cls], geom)
		}
	}
	for cls := range got {
		if len(got[cls]) != len(left.geoms[cls]) {
			t.Fatalf("class %d: %d geoms, want %d", cls, len(got[cls]), len(left.geoms[cls]))
		}
		for g := range got[cls] {
			for k, v := range got[cls][g] {
				if v != left.geoms[cls][g][k] {
					t.Fatalf("class %d geom %d vertex %d: %+v want %+v", cls, g, k, v, left.geoms[cls][g][k])
				}
			}
		}
	}
}
