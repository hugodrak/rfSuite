package sdr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseSpec(t *testing.T) {
	cases := []struct {
		in     string
		idx    int
		serial string
		norm   string
		bad    bool
	}{
		{"", 0, "", "0", false},
		{"0", 0, "", "0", false},
		{" 2 ", 2, "", "2", false},
		{"serial:00001090", -1, "00001090", "serial:00001090", false},
		{"SERIAL: abc ", -1, "abc", "serial:abc", false},
		{"serial:", 0, "", "", true},
		{"-1", 0, "", "", true},
		{"foo", 0, "", "", true},
	}
	for _, c := range cases {
		p, err := Parse(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("Parse(%q): want error", c.in)
			}
			continue
		}
		if err != nil || p.Index != c.idx || p.Serial != c.serial {
			t.Errorf("Parse(%q) = %+v, %v", c.in, p, err)
		}
		if n := Normalize(c.in); n != c.norm {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, n, c.norm)
		}
	}
}

func TestSpecJSON(t *testing.T) {
	var v struct {
		Device Spec `json:"device"`
	}
	for in, want := range map[string]Spec{
		`{"device":0}`:                 "0",
		`{"device":3}`:                 "3",
		`{"device":"1"}`:               "1",
		`{"device":"serial:00001090"}`: "serial:00001090",
		`{"device":null}`:              "",
	} {
		v.Device = "x"
		if err := json.Unmarshal([]byte(in), &v); err != nil || v.Device != want {
			t.Errorf("%s -> %q, %v; want %q", in, v.Device, err, want)
		}
	}
	if err := json.Unmarshal([]byte(`{"device":true}`), &v); err == nil {
		t.Error("bool device: want error")
	}
	b, _ := json.Marshal(struct {
		Device Spec `json:"device"`
	}{"serial:x"})
	if string(b) != `{"device":"serial:x"}` {
		t.Errorf("marshal: %s", b)
	}
}

const twoDevs = `Found 2 device(s):
  0:  Realtek, RTL2838UHIDIR, SN: 00000001
  1:  , , SN: 00001090

No matching devices found.
`

func TestParseList(t *testing.T) {
	got := ParseList(twoDevs)
	want := []Device{
		{Index: 0, Name: "Realtek RTL2838UHIDIR", Serial: "00000001"},
		{Index: 1, Name: "RTL-SDR #1", Serial: "00001090"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if got := ParseList("No supported devices found.\n"); got == nil || len(got) != 0 {
		t.Fatalf("no devices: %+v", got)
	}
}

func TestResolveIn(t *testing.T) {
	devs := ParseList(twoDevs)
	dup := []Device{{0, "a", "00000001"}, {1, "b", "00000001"}}
	cases := []struct {
		spec string
		devs []Device
		want int
		bad  bool
	}{
		{"", devs, 0, false},
		{"1", devs, 1, false},
		{"2", devs, 0, true},
		{"5", nil, 5, false}, // no enumeration: trust the index
		{"serial:00001090", devs, 1, false},
		{"serial:00000001", devs, 0, false},
		{"serial:nope", devs, 0, true},
		{"serial:00000001", dup, 0, true}, // ambiguous stock serials
		{"0", dup, 0, false},
	}
	for _, c := range cases {
		got, err := ResolveIn(c.spec, c.devs)
		if c.bad != (err != nil) || (!c.bad && got != c.want) {
			t.Errorf("ResolveIn(%q) = %d, %v", c.spec, got, err)
		}
	}
}

func TestHelpHasBiasFlag(t *testing.T) {
	sdrHelp := "Usage:\t -f frequency_to_tune_to [Hz]\n\t[-s samplerate (default: 2048000 Hz)]\n\t[-D enable direct sampling (default: off)]\n"
	adsbHelp := sdrHelp + "\t[-T enable bias-T on GPIO PIN 0 (works for rtl-sdr.com v3 dongles)]\n"
	if helpHasBiasFlag(sdrHelp) {
		t.Error("rtl_sdr help: want no -T")
	}
	if !helpHasBiasFlag(adsbHelp) {
		t.Error("rtl_adsb help: want -T")
	}
	if helpHasBiasFlag("\t[-Tx foo]\n") {
		t.Error("-Tx is not -T")
	}
}

// fakeTools installs shell scripts on PATH that log their argv to $FAKE_LOG.
// Tools named in withT advertise -T in their help.
func fakeTools(t *testing.T, names []string, withT map[string]bool) (logf string) {
	t.Helper()
	dir := t.TempDir()
	logf = filepath.Join(dir, "calls.log")
	for _, n := range names {
		help := "Usage:\n\t[-d device_index]\n"
		if withT[n] {
			help += "\t[-T enable bias-T on GPIO PIN 0]\n"
		}
		script := "#!/bin/sh\nif [ \"$1\" = \"-h\" ]; then printf '" + strings.ReplaceAll(help, "\n", "\\n") + "' >&2; exit 1; fi\n" +
			"echo \"" + n + " $*\" >> \"$FAKE_LOG\"\n"
		if err := os.WriteFile(filepath.Join(dir, n), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("FAKE_LOG", logf)
	return logf
}

func readLog(t *testing.T, path string) []string {
	b, _ := os.ReadFile(path)
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestPrepareBiasTee(t *testing.T) {
	ctx := context.Background()

	// tool without -T: rtl_biast is run, no extra args
	logf := fakeTools(t, []string{"rtl_sdr", "rtl_biast"}, nil)
	args, err := PrepareBiasTee(ctx, "rtl_sdr", 1, true)
	if err != nil || args != nil {
		t.Fatalf("no -T: args=%v err=%v", args, err)
	}
	if err := DisableBiasTee(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, logf); !reflect.DeepEqual(got, []string{"rtl_biast -d 1 -b 1", "rtl_biast -d 1 -b 0"}) {
		t.Fatalf("calls: %q", got)
	}

	// off: nothing is touched
	logf = fakeTools(t, []string{"rtl_sdr", "rtl_biast"}, nil)
	if args, err := PrepareBiasTee(ctx, "rtl_sdr", 0, false); err != nil || args != nil {
		t.Fatalf("off: %v %v", args, err)
	}
	if got := readLog(t, logf); got != nil {
		t.Fatalf("off: unexpected calls %q", got)
	}

	// tool with -T: just the flag
	logf = fakeTools(t, []string{"rtl_sdr", "rtl_biast"}, map[string]bool{"rtl_sdr": true})
	if args, err := PrepareBiasTee(ctx, "rtl_sdr", 0, true); err != nil || !reflect.DeepEqual(args, []string{"-T"}) {
		t.Fatalf("-T: %v %v", args, err)
	}
	if got := readLog(t, logf); got != nil {
		t.Fatalf("-T: unexpected calls %q", got)
	}

	// neither -T nor rtl_biast: error
	fakeTools(t, []string{"rtl_sdr"}, nil)
	if _, err := PrepareBiasTee(ctx, "rtl_sdr", 0, true); err == nil {
		t.Fatal("want error without rtl_biast")
	}
	if HasBiasT() {
		t.Fatal("HasBiasT: want false")
	}
}

func TestEnumerateFake(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" > \"$FAKE_LOG\"\nprintf 'Found 2 device(s):\\n  0:  Realtek, RTL2838UHIDIR, SN: 00000001\\n  1:  Realtek, RTL2838UHIDIR, SN: 00001090\\n\\nNo matching devices found.\\n' >&2\nexit 1\n"
	os.WriteFile(filepath.Join(dir, "rtl_test"), []byte(script), 0o755)
	t.Setenv("PATH", dir)
	t.Setenv("FAKE_LOG", filepath.Join(dir, "log"))
	FlushCache()
	defer FlushCache()
	devs, err := List()
	if err != nil || len(devs) != 2 || devs[1].Serial != "00001090" {
		t.Fatalf("List: %+v %v", devs, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "log")); strings.TrimSpace(string(b)) != "-d "+listSerial {
		t.Fatalf("rtl_test args: %q", b)
	}
	if Key("serial:00001090") != "idx:1" || Key("1") != "idx:1" || Key("0") == Key("1") {
		t.Fatalf("Key: %q %q", Key("serial:00001090"), Key("1"))
	}
}
