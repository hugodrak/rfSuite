package sdr

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// rtl_tcp client. rtl_tcp keeps the dongle open and streams raw u8 IQ to
// one TCP client; tuning, sample rate and gain change instantly through
// 5-byte commands (no process restart). Used by FM and future AM/scanner
// modules.

// rtl_tcp command codes (1 byte, followed by a big-endian uint32).
const (
	TCPCmdFreq       = 0x01
	TCPCmdSampleRate = 0x02
	TCPCmdGainMode   = 0x03 // 0 = auto (tuner AGC), 1 = manual
	TCPCmdGain       = 0x04 // tenths of dB
	TCPCmdPPM        = 0x05
	TCPCmdIFGain     = 0x06
	TCPCmdTestMode   = 0x07
	TCPCmdAGC        = 0x08 // RTL2832 digital AGC
	TCPCmdDirect     = 0x09
	TCPCmdOffset     = 0x0a
	TCPCmdXtal       = 0x0b
	TCPCmdTunerXtal  = 0x0c
	TCPCmdGainIndex  = 0x0d
	TCPCmdBiasTee    = 0x0e
)

// TunerNames maps the rtl_tcp header tuner type to a name.
var TunerNames = map[uint32]string{1: "E4000", 2: "FC0012", 3: "FC0013", 4: "FC2580", 5: "R820T", 6: "R828D"}

// TunerGains lists the gain steps (tenths of dB) librtlsdr reports per
// tuner type; rtl_tcp snaps manual gains to the nearest step.
var TunerGains = map[uint32][]int{
	1: {-10, 15, 40, 65, 90, 115, 140, 165, 190, 215, 240, 290, 340, 420},
	2: {-99, -40, 71, 179, 192},
	5: {0, 9, 14, 27, 37, 77, 87, 125, 144, 157, 166, 197, 207, 229, 254, 280, 297, 328, 338, 364, 372, 386, 402, 421, 434, 439, 445, 480, 496},
	6: {0, 9, 14, 27, 37, 77, 87, 125, 144, 157, 166, 197, 207, 229, 254, 280, 297, 328, 338, 364, 372, 386, 402, 421, 434, 439, 445, 480, 496},
}

// RTLTCPConfig configures the spawned rtl_tcp.
type RTLTCPConfig struct {
	Bin        string // default "rtl_tcp" from PATH
	Device     int    // resolved device index
	SampleRate int
	FreqHz     int
	PPM        int
	BiasTee    bool
	// Log receives every non-empty stderr line of rtl_tcp (optional).
	Log func(string)
}

// RTLTCP is a running rtl_tcp process plus its client connection.
type RTLTCP struct {
	cfg  RTLTCPConfig
	addr string
	cmd  *exec.Cmd

	cmu  sync.Mutex // guards conn swap
	conn net.Conn
	wmu  sync.Mutex // serialises command writes

	TunerType uint32
	GainCount uint32

	done    chan struct{} // closed when the process exits
	waitErr error
	closed  atomic.Bool

	lastErr   atomic.Value // string: last error-looking stderr line
	pllErrors atomic.Int64 // "PLL not locked" lines seen
}

// StartRTLTCP spawns rtl_tcp on a free localhost port, waits for it to
// listen, connects and reads the 12-byte header ("RTL0", tuner type, gain
// count). The process is killed when ctx is cancelled or Close is called.
func StartRTLTCP(ctx context.Context, c RTLTCPConfig) (*RTLTCP, error) {
	bin := c.Bin
	if bin == "" {
		bin = "rtl_tcp"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("rtl_tcp not found in PATH (brew install librtlsdr / apt install rtl-sdr)")
	}
	extra, err := PrepareBiasTee(ctx, path, c.Device, c.BiasTee)
	if err != nil {
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	args := []string{"-a", "127.0.0.1", "-p", strconv.Itoa(port), "-d", strconv.Itoa(c.Device)}
	if c.SampleRate > 0 {
		args = append(args, "-s", strconv.Itoa(c.SampleRate))
	}
	if c.FreqHz > 0 {
		args = append(args, "-f", strconv.Itoa(c.FreqHz))
	}
	if c.PPM != 0 {
		args = append(args, "-P", strconv.Itoa(c.PPM))
	}
	args = append(args, extra...)
	cmd := exec.Command(path, args...)
	stderr, _ := cmd.StderrPipe()
	cmd.Stdout = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	t := &RTLTCP{cfg: c, addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), cmd: cmd, done: make(chan struct{})}
	t.lastErr.Store("")
	go t.readStderr(stderr)
	go func() {
		t.waitErr = cmd.Wait()
		close(t.done)
	}()
	stop := context.AfterFunc(ctx, func() { t.Close() })
	if err := t.dial(ctx, 10*time.Second); err != nil {
		stop()
		t.Close()
		return nil, err
	}
	return t, nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func (t *RTLTCP) readStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.Contains(line, "PLL not locked") {
			t.pllErrors.Add(1)
		}
		if strings.Contains(line, "No supported devices found") || strings.Contains(line, "Failed to open") ||
			strings.Contains(line, "usb_claim_interface error") || strings.Contains(line, "Failed to") ||
			strings.Contains(line, "error") {
			t.lastErr.Store(line)
		}
		if t.cfg.Log != nil {
			t.cfg.Log(line)
		}
	}
}

// dial connects (retrying until rtl_tcp listens) and reads the header.
func (t *RTLTCP) dial(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-t.done:
			msg := t.LastError()
			if msg == "" {
				msg = fmt.Sprint(t.waitErr)
			}
			return fmt.Errorf("rtl_tcp exited: %s", msg)
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		conn, err := net.DialTimeout("tcp", t.addr, 500*time.Millisecond)
		if err == nil {
			if err = t.readHeader(conn); err == nil {
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.SetReadBuffer(1 << 20)
					_ = tc.SetNoDelay(true)
				}
				t.cmu.Lock()
				old := t.conn
				t.conn = conn
				t.cmu.Unlock()
				if old != nil {
					old.Close()
				}
				return nil
			}
			conn.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("rtl_tcp: connect %s: %v", t.addr, err)
		}
		select {
		case <-time.After(150 * time.Millisecond):
		case <-t.done:
		case <-ctx.Done():
		}
	}
}

func (t *RTLTCP) readHeader(conn net.Conn) error {
	var h [12]byte
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, h[:]); err != nil {
		return fmt.Errorf("rtl_tcp header: %w", err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	if string(h[:4]) != "RTL0" {
		return fmt.Errorf("rtl_tcp: bad magic %q", h[:4])
	}
	t.TunerType = binary.BigEndian.Uint32(h[4:8])
	t.GainCount = binary.BigEndian.Uint32(h[8:12])
	return nil
}

// Redial reconnects to the same rtl_tcp process (it accepts a new client
// after a disconnect). Fails if the process has exited.
func (t *RTLTCP) Redial(ctx context.Context) error {
	if t.Exited() {
		return errors.New("rtl_tcp has exited")
	}
	return t.dial(ctx, 5*time.Second)
}

// Read reads raw u8 IQ (I,Q interleaved).
func (t *RTLTCP) Read(p []byte) (int, error) {
	t.cmu.Lock()
	c := t.conn
	t.cmu.Unlock()
	if c == nil {
		return 0, net.ErrClosed
	}
	n, err := c.Read(p)
	if err != nil && t.Exited() {
		msg := t.LastError()
		if msg == "" {
			msg = fmt.Sprint(t.waitErr)
		}
		err = fmt.Errorf("rtl_tcp exited: %s", msg)
	}
	return n, err
}

// SetReadDeadline sets a deadline on the current connection.
func (t *RTLTCP) SetReadDeadline(d time.Time) error {
	t.cmu.Lock()
	defer t.cmu.Unlock()
	if t.conn == nil {
		return net.ErrClosed
	}
	return t.conn.SetReadDeadline(d)
}

// Command sends one raw 5-byte command.
func (t *RTLTCP) Command(cmd byte, param uint32) error {
	var b [5]byte
	b[0] = cmd
	binary.BigEndian.PutUint32(b[1:], param)
	t.cmu.Lock()
	c := t.conn
	t.cmu.Unlock()
	if c == nil {
		return net.ErrClosed
	}
	t.wmu.Lock()
	defer t.wmu.Unlock()
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := c.Write(b[:])
	return err
}

func (t *RTLTCP) SetFreq(hz int) error        { return t.Command(TCPCmdFreq, uint32(hz)) }
func (t *RTLTCP) SetSampleRate(sps int) error { return t.Command(TCPCmdSampleRate, uint32(sps)) }
func (t *RTLTCP) SetPPM(ppm int) error        { return t.Command(TCPCmdPPM, uint32(int32(ppm))) }
func (t *RTLTCP) SetAGC(on bool) error        { return t.Command(TCPCmdAGC, b2u(on)) }
func (t *RTLTCP) SetGainIndex(i int) error    { return t.Command(TCPCmdGainIndex, uint32(i)) }
func (t *RTLTCP) SetBiasTee(on bool) error    { return t.Command(TCPCmdBiasTee, b2u(on)) }

// SetGainMode selects manual (true) or tuner automatic gain (false).
func (t *RTLTCP) SetGainMode(manual bool) error { return t.Command(TCPCmdGainMode, b2u(manual)) }

// SetGain sets a manual tuner gain in tenths of dB (switching to manual).
func (t *RTLTCP) SetGain(tenthsDB int) error {
	if err := t.SetGainMode(true); err != nil {
		return err
	}
	return t.Command(TCPCmdGain, uint32(int32(tenthsDB)))
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// TunerName returns the tuner name from the header ("" if unknown).
func (t *RTLTCP) TunerName() string { return TunerNames[t.TunerType] }

// Gains returns the tuner's gain steps in tenths of dB (nil if unknown).
func (t *RTLTCP) Gains() []int { return TunerGains[t.TunerType] }

// LastError returns the last error-looking line rtl_tcp printed.
func (t *RTLTCP) LastError() string { s, _ := t.lastErr.Load().(string); return s }

// PLLErrors returns how many "PLL not locked" lines rtl_tcp printed.
func (t *RTLTCP) PLLErrors() int64 { return t.pllErrors.Load() }

// Done is closed when the rtl_tcp process exits.
func (t *RTLTCP) Done() <-chan struct{} { return t.done }

// Exited reports whether the process has exited.
func (t *RTLTCP) Exited() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// Close disconnects and stops rtl_tcp (SIGTERM so it releases the dongle
// cleanly, then SIGKILL after 3 s). Safe to call more than once.
func (t *RTLTCP) Close() error {
	if !t.closed.CompareAndSwap(false, true) {
		<-t.done
		return nil
	}
	t.cmu.Lock()
	if t.conn != nil {
		t.conn.Close()
	}
	t.cmu.Unlock()
	if t.cmd.Process != nil && !t.Exited() {
		_ = t.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-t.done:
		case <-time.After(3 * time.Second):
			_ = t.cmd.Process.Kill()
			<-t.done
		}
	}
	return nil
}
