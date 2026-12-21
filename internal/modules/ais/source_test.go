package ais

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testSentence = "!AIVDM,1,1,,B,177KQJ5000G?tO`K>RA1wUbN0TKH,0*5C"

type collector struct {
	mu     sync.Mutex
	frames int
	rej    int
	got    chan struct{}
}

func newCollector() *collector { return &collector{got: make(chan struct{}, 100)} }

func (c *collector) sink(f *Frame) {
	c.mu.Lock()
	c.frames++
	c.mu.Unlock()
	c.got <- struct{}{}
}

func (c *collector) reject(int) {
	c.mu.Lock()
	c.rej++
	c.mu.Unlock()
}

func (c *collector) wait(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-c.got:
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout after %d of %d frames", i, n)
		}
	}
}

func TestNMEAUDP(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	addr := pc.LocalAddr().String()
	pc.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newCollector()
	done := make(chan error, 1)
	go func() { done <- NMEAUDP{Addr: addr}.Run(ctx, c.sink, c.reject, func(string) {}) }()
	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn.Write([]byte(testSentence + "\r\n" + strings.Replace(testSentence, "*5C", "*00", 1) + "\r\n"))
		select {
		case <-c.got:
			cancel()
			<-done
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.rej == 0 {
				t.Error("bad checksum not rejected")
			}
			return
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("no frame over UDP")
		}
	}
}

func TestNMEATCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Write([]byte(testSentence + "\r\n" +
			"!AIVDM,2,1,1,A,55?MbV02;H;s<HtKR20EHE:0@T4@Dn2222222216L961O5Gf0NSQEp6ClRp8,0*1C\r\n" +
			"!AIVDM,2,2,1,A,88888888880,2*25\r\n"))
		time.Sleep(200 * time.Millisecond)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newCollector()
	go NMEATCP{Addr: ln.Addr().String()}.Run(ctx, c.sink, c.reject, func(string) {})
	c.wait(t, 2)
}

func TestReplayPacing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.nmea")
	t0 := time.UnixMilli(1765620000000)
	var b strings.Builder
	b.WriteString("#noise -40\n")
	for i := 0; i < 3; i++ {
		b.WriteString(TagBlock(t0.Add(time.Duration(i)*200*time.Millisecond), -20) + testSentence + "\n")
	}
	os.WriteFile(path, []byte(b.String()), 0o644)
	rx := &RxStats{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newCollector()
	start := time.Now()
	go Replay{File: path, Rx: rx}.Run(ctx, c.sink, c.reject, func(string) {})
	c.wait(t, 3)
	if el := time.Since(start); el < 350*time.Millisecond || el > 2*time.Second {
		t.Errorf("3 frames 200 ms apart took %v", el)
	}
	if ri := rx.info(true); ri.NoiseDBFS == nil || *ri.NoiseDBFS != -40 {
		t.Errorf("noise %v", ri.NoiseDBFS)
	}
}
