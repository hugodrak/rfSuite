package sdr

import (
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMain doubles as a fake rtl_tcp when RFSUITE_FAKE_RTLTCP is set: it
// listens on -a/-p, sends the header, streams IQ and logs commands to
// $RFSUITE_FAKE_LOG.
func TestMain(m *testing.M) {
	if os.Getenv("RFSUITE_FAKE_RTLTCP") == "1" {
		fakeRTLTCP()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeRTLTCP() {
	fs := flag.NewFlagSet("rtl_tcp", flag.ExitOnError)
	addr := fs.String("a", "127.0.0.1", "")
	port := fs.String("p", "1234", "")
	fs.String("d", "0", "")
	fs.String("s", "", "")
	fs.String("f", "", "")
	fs.String("P", "", "")
	fs.Bool("T", false, "")
	_ = fs.Parse(os.Args[1:])
	fmt.Fprintln(os.Stderr, "Found Rafael Micro R820T tuner")
	l, err := net.Listen("tcp", net.JoinHostPort(*addr, *port))
	if err != nil {
		os.Exit(1)
	}
	c, err := l.Accept()
	if err != nil {
		os.Exit(1)
	}
	hdr := []byte("RTL0\x00\x00\x00\x05\x00\x00\x00\x1d")
	c.Write(hdr)
	logf, _ := os.OpenFile(os.Getenv("RFSUITE_FAKE_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	go func() {
		var b [5]byte
		for {
			if _, err := io.ReadFull(c, b[:]); err != nil {
				os.Exit(0)
			}
			fmt.Fprintf(logf, "%d %d\n", b[0], int32(binary.BigEndian.Uint32(b[1:])))
		}
	}()
	iq := make([]byte, 4096)
	for i := range iq {
		iq[i] = byte(i)
	}
	for {
		if _, err := c.Write(iq); err != nil {
			os.Exit(0)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRTLTCPClient(t *testing.T) {
	logPath := t.TempDir() + "/cmds.log"
	t.Setenv("RFSUITE_FAKE_RTLTCP", "1")
	t.Setenv("RFSUITE_FAKE_LOG", logPath)
	var lines []string
	c, err := StartRTLTCP(context.Background(), RTLTCPConfig{Bin: os.Args[0], Device: 0, SampleRate: 1200000,
		FreqHz: 100e6, Log: func(s string) { lines = append(lines, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if c.TunerName() != "R820T" || c.GainCount != 29 || len(c.Gains()) != 29 {
		t.Fatalf("header: tuner %q gains %d", c.TunerName(), c.GainCount)
	}
	buf := make([]byte, 1024)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if err := c.SetFreq(99_050_000); err != nil {
		t.Fatal(err)
	}
	_ = c.SetSampleRate(2_400_000)
	_ = c.SetGain(144)
	_ = c.SetPPM(-3)
	_ = c.SetAGC(false)
	deadline := time.Now().Add(3 * time.Second)
	want := "1 99050000\n2 2400000\n3 1\n4 144\n5 -3\n8 0\n"
	var got string
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logPath)
		if got = string(b); got == want {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got != want {
		t.Fatalf("commands:\n%s\nwant:\n%s", got, want)
	}
	c.Close()
	if !c.Exited() {
		t.Fatal("process still running after Close")
	}
	if !strings.Contains(strings.Join(lines, "\n"), "R820T") {
		t.Fatalf("stderr not forwarded: %q", lines)
	}
}
