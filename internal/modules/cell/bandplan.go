package cell

import (
	_ "embed"
	"encoding/json"
	"strconv"
	"sync"
)

//go:embed bandplan_se.json
var bandplanJSON []byte

// BandHolder is an operator using spectrum in a band (no block position).
type BandHolder struct {
	Operator string `json:"operator"`
	MNC      []int  `json:"mnc"`
	BWMHz    *int   `json:"bw_mhz"`
	RAT      string `json:"rat"`
	Note     string `json:"note,omitempty"`
}

type assignment struct {
	Band     string  `json:"band"`
	LoHz     int64   `json:"lo_hz"`
	HiHz     int64   `json:"hi_hz"`
	Operator *string `json:"operator"`
	Verified bool    `json:"verified"`
}

// MNCEntry names a mobile network code.
type MNCEntry struct {
	MCC      int    `json:"mcc"`
	MNC      int    `json:"mnc"`
	Name     string `json:"name"`
	Operator string `json:"operator"`
}

type bandplan struct {
	Compiled    string                  `json:"compiled"`
	Notes       []string                `json:"notes"`
	Sources     []map[string]string     `json:"sources"`
	Holders     map[string][]BandHolder `json:"holders"`
	Assignments []assignment            `json:"assignments"`
	MNC         []MNCEntry              `json:"mnc"`
}

var plan = sync.OnceValue(func() *bandplan {
	var p bandplan
	if err := json.Unmarshal(bandplanJSON, &p); err != nil {
		panic("cell: bandplan_se.json: " + err.Error())
	}
	return &p
})

// operatorAt returns the verified operator of a frequency, or nil.
func operatorAt(band string, hz int64) *string {
	for _, a := range plan().Assignments {
		if a.Band == band && a.Verified && a.Operator != nil && hz >= a.LoHz && hz < a.HiHz {
			s := *a.Operator
			return &s
		}
	}
	return nil
}

// holders returns the operators using spectrum in a band.
func holders(band string) []BandHolder { return plan().Holders[band] }

// MNCName returns the short network name of MCC 240 MNC mnc ("" if unknown).
func MNCName(mnc int) string {
	for _, e := range plan().MNC {
		if e.MNC == mnc {
			return e.Name
		}
	}
	return ""
}

// MNCNames returns all embedded MNC names keyed by "240-NN".
func MNCNames() map[string]string {
	out := map[string]string{}
	for _, e := range plan().MNC {
		out[strconv.Itoa(e.MCC)+"-"+pad2(e.MNC)] = e.Name
	}
	return out
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}
