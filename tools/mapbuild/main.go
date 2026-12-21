// mapbuild builds rfSuite's offline vector basemap: four zoom-tiered tile
// packs (.rfm, see pack.go) plus a sparse place-label list.
//
//	L4  world        Natural Earth 10m                     map zoom <= 4
//	L7  Europe       NE 10m, OSM land/water/roads/rail in   map zoom 5-7
//	                 the Nordic region
//	L10 SE/FI/EE     OpenStreetMap (land, water, rivers,    map zoom 8-10
//	                 roads to secondary, rail, urban)
//	L13 Stockholm    OpenStreetMap, all roads to            map zoom >= 11
//	                 residential, all water
//
// Inputs (download each into its own directory):
//
//	https://osmdata.openstreetmap.de/download/land-polygons-split-4326.zip
//	https://download.geofabrik.de/europe/{sweden,finland,estonia}/<name>-latest-free.shp.zip
//	https://naciscdn.org/naturalearth/10m/... (see neFiles)
//
// Usage:
//
//	go run ./tools/mapbuild -land land-polygons-split-4326.zip -ne DIR \
//	  -osm sweden.shp.zip,finland.shp.zip,estonia.shp.zip -out web/data/map
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var (
	landZip = flag.String("land", "", "osmdata land-polygons-split-4326.zip")
	neDir   = flag.String("ne", "", "directory with Natural Earth 10m zips")
	osmZips = flag.String("osm", "", "comma-separated Geofabrik *-free.shp.zip extracts")
	outDir  = flag.String("out", "web/data/map", "output directory")
	only    = flag.String("levels", "4,7,10,13", "levels to build")
	// detail region (L13), lon/lat
	detail = flag.String("detail", "16.85,58.8,19.45,60.0", "L13 bbox minlon,minlat,maxlon,maxlat")
)

// The OSM extracts cover these NE admin-0 units; NE features inside them are
// dropped where OSM has the same class, and L10 coverage follows them.
var osmCountries = map[string]bool{"SWE": true, "FIN": true, "EST": true, "ALD": true}

var (
	europe = bbox{-32, 30, 52, 75}
	nordic = bbox{4, 53.5, 33, 71.5} // OSM coastline at L7
	osmBox = bbox{10, 53.5, 33, 70.5}
)

type level struct {
	z, extLog2, buffer   int
	tol, minArea, minLen float64 // in level units
	// per-class overrides: {tol, minArea or minLen}
	cls map[int][2]float64
}

func (l level) params(cls int) (tol, minSize float64) {
	if o, ok := l.cls[cls]; ok {
		return o[0], o[1]
	}
	if isPoly(cls) {
		return l.tol, l.minArea
	}
	return l.tol, l.minLen
}

func (l level) pack() *pack { return newPack(l.z, l.extLog2, l.buffer) }

var levels = map[int]level{
	4: {4, 10, 8, 2.5, 8, 6, nil},
	7: {7, 9, 4, 1.0, 1.5, 2.5, map[int][2]float64{clsWater: {1, 4}, clsUrban: {1.5, 8}}},
	10: {10, 9, 4, 1.0, 1.5, 2.5, map[int][2]float64{
		clsWater: {2, 20}, clsUrban: {2, 50}, clsRiver: {1.5, 30}}},
	13: {13, 11, 16, 2, 15, 8, map[int][2]float64{
		clsUrban: {6, 5000}, clsWater: {2, 40}}},
}

func main() {
	flag.Parse()
	if *neDir == "" {
		log.Fatal("-ne is required")
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatal(err)
	}
	cty = loadCountries()
	var det bbox
	if _, err := fmt.Sscanf(*detail, "%g,%g,%g,%g", &det.MinX, &det.MinY, &det.MaxX, &det.MaxY); err != nil {
		log.Fatal("bad -detail: ", err)
	}
	for _, s := range strings.Split(*only, ",") {
		z, _ := strconv.Atoi(strings.TrimSpace(s))
		lv, ok := levels[z]
		if !ok {
			log.Fatalf("unknown level %q", s)
		}
		var p *pack
		switch z {
		case 4:
			p = buildL4(lv)
		case 7:
			p = buildL7(lv)
		case 10:
			p = buildL10(lv)
		case 13:
			p = buildL13(lv, det)
		}
		classBytes = [nClasses]int{}
		write(fmt.Sprintf("l%d.rfm.gz", z), gz(p.encode()))
		log.Printf("L%d bytes by class (land urban water river rail minor major motorway border): %v", z, classBytes)
		log.Printf("L%d: %d tiles with data, %d covered", z, len(p.tiles), len(p.cover))
	}
	if strings.Contains(","+*only+",", ",13,") || *only == "4,7,10,13" {
		buildPlaces()
	}
}

func gz(b []byte) []byte {
	var out bytes.Buffer
	w, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

func write(name string, b []byte) {
	path := filepath.Join(*outDir, name)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("wrote %s (%d bytes)", path, len(b))
}

// ---- sources ----

func neZip(name string) string { return filepath.Join(*neDir, "ne_10m_"+name+".zip") }

func osmList() []string {
	if *osmZips == "" {
		return nil
	}
	return strings.Split(*osmZips, ",")
}

func osmLayer(layer string, clip bbox, cols []string, fn func(*shpRec)) {
	for _, z := range osmList() {
		must(readShp(z, layer, clip, cols, fn))
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// country polygons (NE) of the OSM-covered countries
type ring struct {
	b   bbox
	pts []pt
}

var cty []ring

func loadCountries() []ring {
	var rs []ring
	must(readShp(neZip("admin_0_countries"), "ne_10m_admin_0_countries", bbox{-180, -90, 180, 90}, []string{"adm0_a3"}, func(r *shpRec) {
		if !osmCountries[r.Attr["adm0_a3"]] {
			return
		}
		for _, p := range r.Parts {
			b := bbox{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
			for _, q := range p {
				b.MinX, b.MaxX = math.Min(b.MinX, q.X), math.Max(b.MaxX, q.X)
				b.MinY, b.MaxY = math.Min(b.MinY, q.Y), math.Max(b.MaxY, q.Y)
			}
			rs = append(rs, ring{b, p})
		}
	}))
	return rs
}

func inOSM(x, y float64) bool {
	in := false
	for _, r := range cty {
		if r.b.contains(x, y) && pointInRing(x, y, r.pts) {
			in = !in
		}
	}
	return in
}

// repPoint: a vertex in the middle of the first part.
func repPoint(r *shpRec) pt { p := r.Parts[0]; return p[len(p)/2] }

// addRec projects, simplifies and tiles a record into p.
func addRec(p *pack, lv level, cls int, r *shpRec, seams bool) {
	w := p.world()
	for _, part := range r.Parts {
		if len(part) < 2 {
			continue
		}
		tol, minSize := lv.params(cls)
		g := simplify(project(part, w, seams), tol)
		if isPoly(cls) {
			if len(g) < 4 || ringArea(g) < minSize {
				continue
			}
		} else if len(g) < 2 || lineLen(g) < minSize {
			continue
		}
		p.add(cls, g)
	}
}

// tileRange returns the tile range of a lon/lat box at level z.
func tileRange(b bbox, z int) (x0, y0, x1, y1 int) {
	n := float64(int(1) << z)
	x0 = int(math.Floor(mercX(b.MinX, n)))
	x1 = int(math.Floor(mercX(b.MaxX, n)))
	y0 = int(math.Floor(mercY(b.MaxY, n)))
	y1 = int(math.Floor(mercY(b.MinY, n)))
	m := int(n) - 1
	x0, y0, x1, y1 = max(0, x0), max(0, y0), min(m, x1), min(m, y1)
	return
}

func tileLonLat(x, y float64, z int) (float64, float64) {
	n := math.Exp2(float64(z))
	lon := x/n*360 - 180
	lat := math.Atan(math.Sinh(math.Pi*(1-2*y/n))) * 180 / math.Pi
	return lon, lat
}

func coverBox(p *pack, b bbox) {
	x0, y0, x1, y1 := tileRange(b, p.level)
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			p.cover[tileKey{uint32(x), uint32(y)}] = true
		}
	}
}

// alignBox grows b to the edges of the level-z tiles it touches.
func alignBox(b bbox, z int) bbox {
	x0, y0, x1, y1 := tileRange(b, z)
	lon0, lat1 := tileLonLat(float64(x0), float64(y0), z)
	lon1, lat0 := tileLonLat(float64(x1+1), float64(y1+1), z)
	return bbox{lon0, lat0, lon1, lat1}
}

func inTiles(b bbox, z int) func(x, y int) bool {
	x0, y0, x1, y1 := tileRange(b, z)
	return func(x, y int) bool { return x >= x0 && x <= x1 && y >= y0 && y <= y1 }
}

func neLand(p *pack, lv level, clip bbox) {
	must(readShp(neZip("land"), "ne_10m_land", clip, nil, func(r *shpRec) { addRec(p, lv, clsLand, r, false) }))
}

func osmLand(p *pack, lv level, clip bbox) {
	if *landZip == "" {
		log.Fatal("-land is required")
	}
	must(readShp(*landZip, "land_polygons", clip, nil, func(r *shpRec) { addRec(p, lv, clsLand, r, true) }))
}

func neBorders(p *pack, lv level, clip bbox) {
	must(readShp(neZip("admin_0_boundary_lines_land"), "ne_10m_admin_0_boundary_lines_land", clip, nil, func(r *shpRec) {
		addRec(p, lv, clsBorder, r, false)
	}))
}

func neLakes(p *pack, lv level, clip bbox, skipOSM bool, maxRank int) {
	for _, name := range []string{"lakes", "lakes_europe"} {
		must(readShp(neZip(name), "ne_10m_"+name, clip, []string{"scalerank", "featurecla"}, func(r *shpRec) {
			if sr, err := strconv.Atoi(r.Attr["scalerank"]); err == nil && sr > maxRank {
				return
			}
			if skipOSM && inOSM(repPoint(r).X, repPoint(r).Y) {
				return
			}
			addRec(p, lv, clsWater, r, false)
		}))
	}
}

func neRivers(p *pack, lv level, clip bbox, skipOSM bool) {
	for _, name := range []string{"rivers_lake_centerlines", "rivers_europe"} {
		must(readShp(neZip(name), "ne_10m_"+name, clip, []string{"featurecla"}, func(r *shpRec) {
			if strings.Contains(r.Attr["featurecla"], "Lake Centerline") {
				return
			}
			if skipOSM && inOSM(repPoint(r).X, repPoint(r).Y) {
				return
			}
			addRec(p, lv, clsRiver, r, false)
		}))
	}
}

func neRoadsRail(p *pack, lv level, clip bbox) {
	must(readShp(neZip("roads"), "ne_10m_roads", clip, []string{"type", "expressway", "featurecla"}, func(r *shpRec) {
		if inOSM(repPoint(r).X, repPoint(r).Y) {
			return
		}
		switch {
		case r.Attr["featurecla"] != "Road":
		case r.Attr["expressway"] == "1" || r.Attr["type"] == "Major Highway":
			addRec(p, lv, clsRoadMotorway, r, false)
		case r.Attr["type"] == "Secondary Highway":
			addRec(p, lv, clsRoadMajor, r, false)
		}
	}))
	must(readShp(neZip("railroads"), "ne_10m_railroads", clip, []string{"featurecla"}, func(r *shpRec) {
		if r.Attr["featurecla"] == "Railroad" && !inOSM(repPoint(r).X, repPoint(r).Y) {
			addRec(p, lv, clsRail, r, false)
		}
	}))
}

func neUrban(p *pack, lv level, clip bbox, skipOSM bool) {
	must(readShp(neZip("urban_areas"), "ne_10m_urban_areas", clip, nil, func(r *shpRec) {
		if skipOSM && inOSM(repPoint(r).X, repPoint(r).Y) {
			return
		}
		addRec(p, lv, clsUrban, r, false)
	}))
}

var roadClass = map[string]int{
	"motorway": clsRoadMotorway, "trunk": clsRoadMotorway,
	"primary": clsRoadMajor, "secondary": clsRoadMajor,
	"motorway_link": clsRoadMotorway, "trunk_link": clsRoadMotorway,
	"primary_link": clsRoadMajor, "secondary_link": clsRoadMajor,
	"tertiary": clsRoadMinor, "tertiary_link": clsRoadMinor, "unclassified": clsRoadMinor,
	"residential": clsRoadMinor, "living_street": clsRoadMinor,
}

func osmRoads(p *pack, lv level, clip bbox, allow func(fclass string) bool) {
	osmLayer("gis_osm_roads_free_1", clip, []string{"fclass", "tunnel"}, func(r *shpRec) {
		c, ok := roadClass[r.Attr["fclass"]]
		if ok && allow(r.Attr["fclass"]) {
			addRec(p, lv, c, r, false)
		}
	})
}

func osmRail(p *pack, lv level, clip bbox, kinds ...string) {
	osmLayer("gis_osm_railways_free_1", clip, []string{"fclass", "tunnel"}, func(r *shpRec) {
		if r.Attr["tunnel"] == "T" {
			return
		}
		for _, k := range kinds {
			if r.Attr["fclass"] == k {
				addRec(p, lv, clsRail, r, false)
				return
			}
		}
	})
}

func osmWater(p *pack, lv level, clip bbox) {
	osmLayer("gis_osm_water_a_free_1", clip, []string{"fclass"}, func(r *shpRec) {
		switch r.Attr["fclass"] {
		case "water", "reservoir", "river", "dock":
			addRec(p, lv, clsWater, r, false)
		}
	})
}

func osmWaterways(p *pack, lv level, clip bbox, kinds ...string) {
	osmLayer("gis_osm_waterways_free_1", clip, []string{"fclass"}, func(r *shpRec) {
		for _, k := range kinds {
			if r.Attr["fclass"] == k {
				addRec(p, lv, clsRiver, r, false)
				return
			}
		}
	})
}

func osmUrban(p *pack, lv level, clip bbox) {
	osmLayer("gis_osm_landuse_a_free_1", clip, []string{"fclass"}, func(r *shpRec) {
		switch r.Attr["fclass"] {
		case "residential", "commercial", "industrial", "retail":
			addRec(p, lv, clsUrban, r, false)
		}
	})
}

// ---- levels ----

var world = bbox{-180, -85, 180, 85}

func buildL4(lv level) *pack {
	p := lv.pack()
	coverBox(p, world)
	neLand(p, lv, world)
	neLakes(p, lv, world, false, 4)
	neBorders(p, lv, world)
	return p
}

func buildL7(lv level) *pack {
	p := lv.pack()
	coverBox(p, europe)
	nord := inTiles(nordic, p.level)
	p.filter = func(x, y int) bool { return !nord(x, y) }
	neLand(p, lv, europe)
	p.filter = nord
	osmLand(p, lv, alignBox(nordic, p.level))
	p.filter = nil
	osmWater(p, lv, osmBox)
	neLakes(p, lv, europe, true, 99)
	neRivers(p, lv, europe, false)
	neUrban(p, lv, europe, false)
	osmRail(p, lv, osmBox, "rail")
	osmRoads(p, lv, osmBox, func(f string) bool { return f == "motorway" || f == "trunk" || f == "primary" })
	neRoadsRail(p, lv, europe)
	neBorders(p, lv, europe)
	return p
}

// l10Cover marks tiles near the OSM-covered countries (4x4 samples per tile,
// dilated by two tiles so the outer archipelago is included).
func l10Cover(p *pack) {
	x0, y0, x1, y1 := tileRange(osmBox, p.level)
	hit := map[tileKey]bool{}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			for s := 0; s < 16; s++ {
				lon, lat := tileLonLat(float64(x)+(float64(s%4)+0.5)/4, float64(y)+(float64(s/4)+0.5)/4, p.level)
				if inOSM(lon, lat) {
					hit[tileKey{uint32(x), uint32(y)}] = true
					break
				}
			}
		}
	}
	for k := range hit {
		for dy := -2; dy <= 2; dy++ {
			for dx := -2; dx <= 2; dx++ {
				p.cover[tileKey{uint32(int(k.X) + dx), uint32(int(k.Y) + dy)}] = true
			}
		}
	}
}

func boxOfCover(p *pack) bbox {
	b := bbox{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for k := range p.cover {
		lon0, lat0 := tileLonLat(float64(k.X), float64(k.Y+1), p.level)
		lon1, lat1 := tileLonLat(float64(k.X+1), float64(k.Y), p.level)
		b.MinX, b.MinY = math.Min(b.MinX, lon0), math.Min(b.MinY, lat0)
		b.MaxX, b.MaxY = math.Max(b.MaxX, lon1), math.Max(b.MaxY, lat1)
	}
	return b
}

func buildL10(lv level) *pack {
	p := lv.pack()
	l10Cover(p)
	cb := boxOfCover(p)
	p.filter = func(x, y int) bool { return p.cover[tileKey{uint32(x), uint32(y)}] }
	osmLand(p, lv, cb)
	osmUrban(p, lv, cb)
	neUrban(p, lv, cb, true)
	osmWater(p, lv, cb)
	neLakes(p, lv, cb, true, 99)
	osmWaterways(p, lv, cb, "river", "canal")
	neRivers(p, lv, cb, true)
	osmRail(p, lv, cb, "rail")
	osmRoads(p, lv, cb, func(f string) bool { return !strings.HasSuffix(f, "_link") && roadClass[f] != clsRoadMinor })
	neRoadsRail(p, lv, cb)
	neBorders(p, lv, cb)
	return p
}

func buildL13(lv level, det bbox) *pack {
	p := lv.pack()
	det = alignBox(det, p.level)
	coverBox(p, det)
	p.filter = inTiles(det, p.level)
	osmLand(p, lv, det)
	osmUrban(p, lv, det)
	osmWater(p, lv, det)
	osmWaterways(p, lv, det, "river", "canal")
	osmRail(p, lv, det, "rail", "light_rail", "subway", "tram", "narrow_gauge")
	osmRoads(p, lv, det, func(string) bool { return true })
	neBorders(p, lv, det)
	return p
}

// ---- places ----

// buildPlaces writes places.json: [[lon, lat, minZoom, name], ...] sorted by
// minZoom so the client can label greedily in priority order.
func buildPlaces() {
	type place struct {
		lon, lat float64
		z        int
		pop      int
		name     string
	}
	var ps []place
	osmLayer("gis_osm_places_free_1", osmBox, []string{"fclass", "name", "population"}, func(r *shpRec) {
		pop, _ := strconv.Atoi(r.Attr["population"])
		z := 0
		switch r.Attr["fclass"] {
		case "national_capital":
			z = 4
		case "city":
			z = 6
			if pop >= 200000 {
				z = 5
			}
		case "town":
			z = 8
			if pop >= 20000 {
				z = 7
			}
		case "village":
			z = 11
		case "suburb":
			z = 12
		default:
			return
		}
		if r.Attr["name"] == "" {
			return
		}
		q := r.Parts[0][0]
		ps = append(ps, place{q.X, q.Y, z, pop, r.Attr["name"]})
	})
	must(readShp(neZip("populated_places_simple"), "ne_10m_populated_places_simple", world,
		[]string{"name", "scalerank", "pop_max", "adm0cap"}, func(r *shpRec) {
			q := r.Parts[0][0]
			if len(osmList()) > 0 && inOSM(q.X, q.Y) {
				return
			}
			sr, _ := strconv.Atoi(r.Attr["scalerank"])
			pop, _ := strconv.Atoi(r.Attr["pop_max"])
			z := 3 + sr/2
			if r.Attr["adm0cap"] == "1" || r.Attr["adm0cap"] == "1.0" || strings.HasPrefix(r.Attr["adm0cap"], "1") {
				z = min(z, 4)
			}
			if sr > 9 || sr > 3 && !europe.contains(q.X, q.Y) {
				return
			}
			ps = append(ps, place{q.X, q.Y, z, pop, r.Attr["name"]})
		}))
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].z != ps[j].z {
			return ps[i].z < ps[j].z
		}
		return ps[i].pop > ps[j].pop
	})
	out := make([][]any, len(ps))
	for i, p := range ps {
		out[i] = []any{math.Round(p.lon*1e3) / 1e3, math.Round(p.lat*1e3) / 1e3, p.z, p.name}
	}
	b, _ := json.Marshal(out)
	write("places.json", b)
}
