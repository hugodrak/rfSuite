// geostrip reduces Natural Earth GeoJSON to geometry + name with rounded coords.
// Usage: go run ./tools/geostrip in.geojson out.geojson
package main

import (
	"encoding/json"
	"math"
	"os"
)

type fc struct {
	Type     string    `json:"type"`
	Features []feature `json:"features"`
}
type feature struct {
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties"`
	Geometry   map[string]any `json:"geometry"`
}

func round(v any) any {
	switch t := v.(type) {
	case float64:
		return math.Round(t*1000) / 1000
	case []any:
		for i := range t {
			t[i] = round(t[i])
		}
	}
	return v
}

func main() {
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	var in fc
	if err := json.Unmarshal(b, &in); err != nil {
		panic(err)
	}
	for i := range in.Features {
		f := &in.Features[i]
		name, _ := f.Properties["NAME"].(string)
		if name == "" {
			name, _ = f.Properties["name"].(string)
		}
		f.Properties = map[string]any{"n": name}
		f.Geometry["coordinates"] = round(f.Geometry["coordinates"])
	}
	out, _ := json.Marshal(in)
	if err := os.WriteFile(os.Args[2], out, 0o644); err != nil {
		panic(err)
	}
}
