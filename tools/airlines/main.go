// airlines converts OpenFlights airlines.dat (ODbL) into the compact table
// embedded by internal/acdb. Usage: go run ./tools/airlines airlines.dat internal/acdb/airlines.tsv
package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

func main() {
	f, err := os.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	r := csv.NewReader(f)
	r.LazyQuotes = true
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		panic(err)
	}
	icaoRe := regexp.MustCompile(`^[A-Z]{3}$`)
	type rec struct {
		name, callsign, country string
		active                  bool
	}
	best := map[string]rec{}
	clean := func(s string) string {
		if s == `\N` {
			return ""
		}
		return strings.TrimSpace(strings.ReplaceAll(s, "\t", " "))
	}
	for _, row := range rows {
		if len(row) < 8 || !icaoRe.MatchString(row[4]) {
			continue
		}
		n := rec{clean(row[1]), clean(row[5]), clean(row[6]), row[7] == "Y"}
		if old, ok := best[row[4]]; ok && (old.active || !n.active) {
			continue
		}
		best[row[4]] = n
	}
	keys := make([]string, 0, len(best))
	for k := range best {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteString("# ICAO\tname\tcallsign\tcountry  (source: OpenFlights airlines.dat, ODbL)\n")
	for _, k := range keys {
		r := best[k]
		fmt.Fprintf(&sb, "%s\t%s\t%s\t%s\n", k, r.name, r.callsign, r.country)
	}
	if err := os.WriteFile(os.Args[2], []byte(sb.String()), 0o644); err != nil {
		panic(err)
	}
	fmt.Println(len(keys), "airlines")
}
