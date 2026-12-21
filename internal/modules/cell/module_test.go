package cell

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/ocid"
)

func TestModuleSimAPI(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real-time sim for a few seconds")
	}
	dir := t.TempDir()
	store, _ := config.Load(filepath.Join(dir, "rfs.json"))
	store.Update(func(c *config.Config) {
		c.DataDir = dir
		c.Cell.Source = "sim"
		c.FM.Source = "rtltcp"
		c.FM.PPM = 7
	})
	m := New(store)
	mux := http.NewServeMux()
	m.Mount(mux, "/api/cell/")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	do := func(method, path, body string, want int) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
		}
		return b
	}
	state := func() State {
		t.Helper()
		var s State
		if err := json.Unmarshal(do("GET", "/api/cell/state", "", 200), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	do("POST", "/api/cell/scan", `{"bands":["B20"]}`, http.StatusConflict) // not running
	do("POST", "/api/cell/scan", `{"bands":["B99"]}`, http.StatusBadRequest)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	do("POST", "/api/cell/scan", `{"bands":["b20","B28"]}`, 200)
	deadline := time.Now().Add(40 * time.Second)
	sawProgress := false
	for {
		s := state()
		if s.Scan.Running && s.Scan.Phase != nil && s.Scan.Progress > 0 {
			sawProgress = true
		}
		if s.Mode == "idle" && s.Scan.LastMS != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scan did not finish: %+v", s.Scan)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !sawProgress {
		t.Error("never saw scan progress")
	}
	s := state()
	pcis := map[string]bool{}
	for _, c := range s.Cells {
		pcis[c.RAT+"-"+strconv.Itoa(c.PCI)] = true
		if c.RAT == "NR" && (c.MIB != nil || c.PBCHDecoded || c.PBCHNote == "" || c.GSCN == nil || *c.GSCN != 1932) {
			t.Errorf("NR cell: %+v", c)
		}
		if c.RAT == "LTE" && (c.EARFCN == nil || c.MIB == nil || c.MIB.BWRB != 50) {
			t.Errorf("LTE cell: %+v mib %+v", c, c.MIB)
		}
	}
	for _, want := range []string{"LTE-123", "LTE-124", "LTE-57", "LTE-412", "LTE-88", "NR-517"} {
		if !pcis[want] {
			t.Errorf("missing %s (have %v)", want, pcis)
		}
	}
	rats := map[int64]string{}
	for _, c := range s.Carriers {
		rats[c.CenterHz] = c.RAT
		if c.BWHz == nil || *c.BWHz != 10_000_000 {
			t.Errorf("carrier %s bw %v", c.ID, c.BWHz)
		}
	}
	if rats[796_000_000] != "LTE" || rats[773_000_000] != "NR" || len(s.Carriers) != 5 {
		t.Errorf("carriers: %+v", s.Carriers)
	}
	if s.PPMEst == nil || math.Abs(s.PPMEst.PPM-SimTrueErrPPM) > 0.05 || s.PPMEst.NCells < 4 {
		t.Fatalf("ppm_est %+v", s.PPMEst)
	}
	var bs []BandScan
	json.Unmarshal(do("GET", "/api/cell/bandscan", "", 200), &bs)
	if len(bs) != 2 || bs[0].Band != "B28" || len(bs[0].DB) != (788-758+2)*40+1 || bs[0].StepHz != 25_000 {
		t.Fatalf("bandscan: %d bands", len(bs))
	}

	// monitor one carrier
	do("POST", "/api/cell/monitor", `{"carrier_id":"B99-1"}`, 404)
	do("POST", "/api/cell/monitor", `{"carrier_id":"B20-796000000"}`, 200)
	before := 0
	for _, c := range state().Cells {
		if c.ID == "LTE-796000000-123" {
			before = c.Seen
		}
	}
	time.Sleep(2 * time.Second)
	s = state()
	if s.Mode != "monitor" || s.Monitor.CarrierID == nil {
		t.Fatalf("mode %s", s.Mode)
	}
	for _, c := range s.Cells {
		if c.ID == "LTE-796000000-123" && c.Seen < before+2 {
			t.Errorf("monitor did not update: seen %d → %d", before, c.Seen)
		}
	}
	do("POST", "/api/cell/monitor", `{"carrier_id":null}`, 200)
	if state().Mode != "idle" {
		t.Fatal("monitor null should go idle")
	}
	do("POST", "/api/cell/gain", `{"gain":"35"}`, 200)
	if g := state().Receiver.GainDB; g == nil || math.Abs(*g-34.0) > 1.1 {
		t.Errorf("gain %v", g)
	}

	// apply-ppm: sim only touches the cell config
	var ap ApplyPPMResult
	json.Unmarshal(do("POST", "/api/cell/apply-ppm", "", 200), &ap)
	if ap.PPM != 3 || len(ap.Applied) != 1 || ap.Applied[0].Module != "cell" || len(ap.Skipped) != 4 {
		t.Fatalf("apply-ppm %+v", ap)
	}
	if c := store.Get(); c.Cell.PPM != 3 || c.FM.PPM != 7 {
		t.Fatalf("ppm written: cell %d fm %d", c.Cell.PPM, c.FM.PPM)
	}

	// sightings log persists
	m.slog.flush()
	var lg []Sighting
	json.Unmarshal(do("GET", "/api/cell/log?n=3", "", 200), &lg)
	if len(lg) != 3 {
		t.Fatalf("log %d", len(lg))
	}
	if b, err := os.ReadFile(filepath.Join(dir, logFile)); err != nil || strings.Count(string(b), "\n") < 6 {
		t.Fatalf("log file: %v", err)
	}

	// synthetic tower fixture
	var st ocid.Status
	json.Unmarshal(do("GET", "/api/cell/ocid", "", 200), &st)
	if !st.Present || !st.Synthetic {
		t.Fatalf("ocid %+v", st)
	}
	var sites []ocid.Site
	json.Unmarshal(do("GET", "/api/cell/towers?bbox=59.0,17.5,59.7,18.6&radio=LTE,NR&limit=7", "", 200), &sites)
	if len(sites) != 7 || sites[0].Radios["GSM"] != 0 {
		t.Fatalf("sites %+v", sites)
	}
	var cells []ocid.Cell
	json.Unmarshal(do("GET", "/api/cell/towers?bbox=59.0,17.5,59.7,18.6&group=cell&mnc=1&limit=5", "", 200), &cells)
	if len(cells) != 5 || cells[0].Operator != "Telia" {
		t.Fatalf("cells %+v", cells)
	}
	json.Unmarshal(do("GET", "/api/cell/towers/near?lat=59.33&lon=18.07&n=4", "", 200), &sites)
	if len(sites) != 4 || sites[0].DistanceM == nil {
		t.Fatalf("near %+v", sites)
	}
	do("GET", "/api/cell/towers?bbox=1,2,3", "", 400)
	do("POST", "/api/cell/ocid/update", "", http.StatusForbidden) // online off
	store.Update(func(c *config.Config) { c.Online.Enabled = true })
	do("POST", "/api/cell/ocid/update", "", http.StatusBadRequest) // no token
}
