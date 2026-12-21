package adsb

import "math"

const nz = 15.0

// cprNL is the number of longitude zones for a given latitude.
func cprNL(lat float64) int {
	lat = math.Abs(lat)
	if lat < 1e-9 {
		return 59
	}
	if lat == 87 {
		return 2
	}
	if lat > 87 {
		return 1
	}
	a := 1 - math.Cos(math.Pi/(2*nz))
	b := math.Cos(math.Pi / 180 * lat)
	return int(math.Floor(2 * math.Pi / math.Acos(1-a/(b*b))))
}

func mod(a, b float64) float64 {
	r := math.Mod(a, b)
	if r < 0 {
		r += b
	}
	return r
}

// cprGlobalAirborne decodes an even/odd pair. latE etc are raw 17-bit values.
// oddNewest selects which frame the result is computed for.
func cprGlobalAirborne(latE, lonE, latO, lonO int, oddNewest bool) (lat, lon float64, ok bool) {
	const scale = 131072.0
	le, lo := float64(latE)/scale, float64(latO)/scale
	ne, no := float64(lonE)/scale, float64(lonO)/scale
	dLat0, dLat1 := 360.0/60, 360.0/59
	j := math.Floor(59*le - 60*lo + 0.5)
	rlat0 := dLat0 * (mod(j, 60) + le)
	rlat1 := dLat1 * (mod(j, 59) + lo)
	if rlat0 >= 270 {
		rlat0 -= 360
	}
	if rlat1 >= 270 {
		rlat1 -= 360
	}
	if rlat0 < -90 || rlat0 > 90 || rlat1 < -90 || rlat1 > 90 {
		return 0, 0, false
	}
	nl := cprNL(rlat0)
	if nl != cprNL(rlat1) {
		return 0, 0, false
	}
	if oddNewest {
		lat = rlat1
		ni := max(nl-1, 1)
		m := math.Floor(ne*float64(nl-1) - no*float64(nl) + 0.5)
		lon = (360 / float64(ni)) * (mod(m, float64(ni)) + no)
	} else {
		lat = rlat0
		ni := max(nl, 1)
		m := math.Floor(ne*float64(nl-1) - no*float64(nl) + 0.5)
		lon = (360 / float64(ni)) * (mod(m, float64(ni)) + ne)
	}
	if lon >= 180 {
		lon -= 360
	}
	return lat, lon, true
}

// cprLocal decodes a single frame relative to a reference position.
// surface frames use a 90 degree zone instead of 360.
func cprLocal(latCpr, lonCpr int, odd bool, refLat, refLon float64, surface bool) (lat, lon float64) {
	const scale = 131072.0
	zone := 360.0
	if surface {
		zone = 90.0
	}
	i := 0.0
	if odd {
		i = 1
	}
	yz := float64(latCpr) / scale
	xz := float64(lonCpr) / scale
	dLat := zone / (60 - i)
	j := math.Floor(refLat/dLat) + math.Floor(mod(refLat, dLat)/dLat-yz+0.5)
	lat = dLat * (j + yz)
	nl := float64(cprNL(lat)) - i
	if nl < 1 {
		nl = 1
	}
	dLon := zone / nl
	m := math.Floor(refLon/dLon) + math.Floor(mod(refLon, dLon)/dLon-xz+0.5)
	lon = dLon * (m + xz)
	return
}

// haversine distance in nautical miles.
func distanceNM(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 3440.065
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp := p2 - p1
	dl := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}

// bearingDeg is the initial great-circle bearing from point 1 to 2.
func bearingDeg(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dl := (lon2 - lon1) * math.Pi / 180
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	return mod(math.Atan2(y, x)*180/math.Pi, 360)
}
