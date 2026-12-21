package adsb

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeRTL puts logging stand-ins for librtlsdr tools on PATH. Nothing here
// touches real hardware.
func fakeRTL(t *testing.T, withT map[string]bool, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	logf := filepath.Join(dir, "calls.log")
	for _, n := range names {
		help := `Usage:\n\t[-d device_index]\n`
		if withT[n] {
			help += `\t[-T enable bias-T on GPIO PIN 0]\n`
		}
		script := "#!/bin/sh\nif [ \"$1\" = \"-h\" ]; then printf '" + help + "' >&2; exit 1; fi\necho \"" + n + " $*\" >> \"$FAKE_LOG\"\n"
		if err := os.WriteFile(filepath.Join(dir, n), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("FAKE_LOG", logf)
	return logf
}

func calls(path string) []string {
	b, _ := os.ReadFile(path)
	if s := strings.TrimSpace(string(b)); s != "" {
		return strings.Split(s, "\n")
	}
	return nil
}

// runUntil runs src until the log has n lines (bounded), then stops it.
func runUntil(t *testing.T, src Source, logf string, n int) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, func([]byte, float64) {}, func(string) {}) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(calls(logf)) < n && time.Now().Before(deadline) {
		select {
		case err := <-done:
			cancel()
			t.Fatalf("source returned early: %v (calls %q)", err, calls(logf))
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("source did not stop")
	}
	return calls(logf)
}

func TestRTLSDRBiasTeeViaBiasT(t *testing.T) {
	logf := fakeRTL(t, nil, "rtl_sdr", "rtl_biast")
	got := runUntil(t, RTLSDR{Device: 1, Gain: "40.2", BiasTee: true}, logf, 2)
	want := []string{
		"rtl_biast -d 1 -b 1",
		"rtl_sdr -f 1090000000 -s 2400000 -d 1 -g 40.2 -",
		"rtl_biast -d 1 -b 0",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls:\n got %q\nwant %q", got, want)
	}
}

func TestRTLSDRBiasTeeViaFlag(t *testing.T) {
	logf := fakeRTL(t, map[string]bool{"rtl_sdr": true}, "rtl_sdr", "rtl_biast")
	got := runUntil(t, RTLSDR{Device: 0, BiasTee: true}, logf, 1)
	want := []string{
		"rtl_sdr -f 1090000000 -s 2400000 -d 0 -g 49.6 -T -",
		"rtl_biast -d 0 -b 0", // tools leave GPIO 0 on at close
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls:\n got %q\nwant %q", got, want)
	}
}

func TestRTLSDRBiasTeeOffUntouched(t *testing.T) {
	logf := fakeRTL(t, nil, "rtl_sdr", "rtl_biast")
	got := runUntil(t, RTLSDR{Device: 0, PPM: 3}, logf, 1)
	want := []string{"rtl_sdr -f 1090000000 -s 2400000 -d 0 -g 49.6 -p 3 -"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls:\n got %q\nwant %q", got, want)
	}
}

func TestRTLAdsbBiasTee(t *testing.T) {
	logf := fakeRTL(t, map[string]bool{"rtl_adsb": true}, "rtl_adsb", "rtl_biast")
	got := runUntil(t, RTLAdsb{Device: 2, Gain: "auto", BiasTee: true}, logf, 1)
	want := []string{"rtl_adsb -d 2 -T", "rtl_biast -d 2 -b 0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls:\n got %q\nwant %q", got, want)
	}
}

func TestRTLSDRBiasTeeUnavailable(t *testing.T) {
	fakeRTL(t, nil, "rtl_sdr")
	err := RTLSDR{BiasTee: true}.Run(context.Background(), func([]byte, float64) {}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "rtl_biast") {
		t.Fatalf("want rtl_biast error, got %v", err)
	}
}
