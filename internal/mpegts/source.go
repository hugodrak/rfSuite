package mpegts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Run reads the transport stream at src into d until ctx ends or the
// source fails. src is udp://[@]host:port (multicast joins the group;
// RTP headers are stripped), http(s)://... (HDHomeRun /auto/v<ch>,
// tvheadend), or a file path (read once).
func Run(ctx context.Context, src string, d *Demux) error {
	src = strings.TrimSpace(src)
	switch {
	case src == "":
		return errors.New("no TS source configured (tv.ts_url)")
	case strings.HasPrefix(src, "udp://"):
		return runUDP(ctx, strings.TrimPrefix(strings.TrimPrefix(src, "udp://"), "@"), d)
	case strings.HasPrefix(src, "http://"), strings.HasPrefix(src, "https://"):
		return runHTTP(ctx, src, d)
	default:
		f, err := os.Open(strings.TrimPrefix(src, "file://"))
		if err != nil {
			return err
		}
		defer f.Close()
		go func() { <-ctx.Done(); f.Close() }()
		_, err = io.Copy(d, f)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		<-ctx.Done() // keep the tables: a file is read once
		return nil
	}
}

func runUDP(ctx context.Context, addr string, d *Demux) error {
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return err
	}
	var c *net.UDPConn
	if ua.IP != nil && ua.IP.IsMulticast() {
		c, err = net.ListenMulticastUDP("udp", nil, ua)
	} else {
		c, err = net.ListenUDP("udp", ua)
	}
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetReadBuffer(4 << 20)
	go func() { <-ctx.Done(); c.Close() }()
	buf := make([]byte, 65536)
	for {
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, _, err := c.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return fmt.Errorf("no UDP data on %s for 10 s", addr)
			}
			return err
		}
		p := buf[:n]
		// RTP (RFC 2250): 12-byte header (+CSRCs) before the TS packets
		if n >= 12 && p[0] != 0x47 && p[0]>>6 == 2 {
			h := 12 + 4*int(p[0]&0x0f)
			if h < n && p[h] == 0x47 {
				p = p[h:]
			}
		}
		d.Write(p)
	}
}

func runHTTP(ctx context.Context, src string, d *Demux) error {
	if _, err := url.Parse(src); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http %s", resp.Status)
	}
	_, err = io.Copy(d, resp.Body)
	if ctx.Err() != nil {
		return nil
	}
	if err == nil {
		err = errors.New("stream ended")
	}
	return err
}
