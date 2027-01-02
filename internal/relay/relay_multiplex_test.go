package relay_test

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/mock"
	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/relay"
	"github.com/slaesh/carvera-bridge/internal/transport"
	"github.com/slaesh/carvera-bridge/internal/xmodem"
)

type frameConnReader struct {
	conn    net.Conn
	dec     *protocol.FrameDecoder
	pending []protocol.Frame
}

func newFrameConnReader(conn net.Conn) *frameConnReader {
	return &frameConnReader{conn: conn, dec: protocol.NewFrameDecoder()}
}

func (r *frameConnReader) readType(t *testing.T, wantType byte, timeout time.Duration) protocol.Frame {
	t.Helper()
	buf := make([]byte, 4096)
	deadline := time.Now().Add(timeout)
	for {
		for i, f := range r.pending {
			if f.Type == wantType {
				r.pending = append(r.pending[:i], r.pending[i+1:]...)
				return f
			}
		}
		if !time.Now().Before(deadline) {
			break
		}
		step := 150 * time.Millisecond
		if rem := time.Until(deadline); rem < step {
			step = rem
		}
		_ = r.conn.SetReadDeadline(time.Now().Add(step))
		n, err := r.conn.Read(buf)
		if n > 0 {
			r.pending = append(r.pending, r.dec.Feed(buf[:n])...)
			continue
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			t.Fatalf("read error waiting for frame 0x%02X: %v", wantType, err)
		}
	}
	t.Fatalf("timed out waiting for frame 0x%02X", wantType)
	return protocol.Frame{}
}

func readFrameWithTimeout(t *testing.T, conn net.Conn, dec *protocol.FrameDecoder, wantType byte, timeout time.Duration) protocol.Frame {
	t.Helper()
	r := &frameConnReader{conn: conn, dec: dec}
	return r.readType(t, wantType, timeout)
}

func TestMultiplexRelayTwoControllersAndREST(t *testing.T) {
	mk, err := mock.StartCarveraServer("2.3.1c-ctrlprio")
	if err != nil {
		t.Fatalf("start mock: %v", err)
	}
	defer mk.Close()

	tr := transport.NewTCPTransport("tcp://" + mk.Addr())
	mgr := machine.NewManager(tr, true)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer mgr.Close()
	if err := mgr.PollStatus(); err != nil {
		t.Fatalf("initial PollStatus: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv := relay.NewServer(mgr, addr, "TestMux", "", 0)
	srv.SetMode(relay.ModeMultiplex, 2)
	if srv.Mode() != relay.ModeMultiplex {
		t.Fatalf("expected multiplex mode, got %s", srv.Mode())
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = srv.Run(ctx)
	}()

	dial := func() net.Conn {
		var c net.Conn
		var derr error
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			c, derr = net.DialTimeout("tcp", addr, 100*time.Millisecond)
			if derr == nil {
				return c
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("dial failed: %v", derr)
		return nil
	}

	c1 := dial()
	defer c1.Close()
	c2 := dial()
	defer c2.Close()

	// Wait for both clients to register.
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && srv.ClientCount() < 2 {
		time.Sleep(15 * time.Millisecond)
	}
	if srv.ClientCount() != 2 {
		t.Fatalf("expected 2 concurrent clients, got %d", srv.ClientCount())
	}
	// Ownership remains OwnerBridge (REST writes stay allowed!).
	if mgr.Snapshot().Owner != machine.OwnerBridge {
		t.Fatalf("expected OwnerBridge in multiplex mode, got %s", mgr.Snapshot().Owner)
	}

	// Third client exceeds maxClients=2 and must be rejected.
	c3 := dial()
	_ = c3.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	tmp := make([]byte, 16)
	if _, rerr := c3.Read(tmp); rerr == nil {
		t.Fatalf("expected 3rd client to be rejected when maxClients=2")
	}
	_ = c3.Close()

	// Both clients send raw ASCII `echo echo\n` handshake (must be ignored silently).
	_, _ = c1.Write([]byte("echo echo\n"))
	_, _ = c2.Write([]byte("echo echo\n"))

	// Both clients poll `?` concurrently and receive cached 0x81 status frames.
	dec1 := protocol.NewFrameDecoder()
	dec2 := protocol.NewFrameDecoder()
	qFrame := protocol.BuildFrame(protocol.PTypeCtrlSingle, []byte("?"))
	_, _ = c1.Write(qFrame)
	_, _ = c2.Write(qFrame)
	st1 := readFrameWithTimeout(t, c1, dec1, protocol.PTypeStatusRes, 2*time.Second)
	st2 := readFrameWithTimeout(t, c2, dec2, protocol.PTypeStatusRes, 2*time.Second)
	if !strings.Contains(string(st1.Payload), "<") || !strings.Contains(string(st2.Payload), "<") {
		t.Fatalf("expected valid status payloads, got %q and %q", st1.Payload, st2.Payload)
	}

	// Controller #1 sends `baud 1500000` -> answered locally with 0x90 "ok".
	_, _ = c1.Write(protocol.BuildFrame(protocol.PTypeCtrlMulti, []byte("baud 1500000")))
	okFrame := readFrameWithTimeout(t, c1, dec1, protocol.PTypeNormalInfo, 2*time.Second)
	if !strings.Contains(strings.ToLower(string(okFrame.Payload)), "ok") {
		t.Fatalf("expected local ok for baud, got %q", okFrame.Payload)
	}

	// REST API stays usable concurrently without 409!
	if _, err := mgr.SendMDI("version"); err != nil {
		t.Fatalf("expected REST SendMDI to succeed with 2 multiplex controllers connected, got %v", err)
	}

	// Controller #1 runs `ls -e -s /sd/gcodes` -> gets PTYPE_LOAD_FINISH (0x84).
	_, _ = c1.Write(protocol.BuildFrame(protocol.PTypeCtrlMulti, []byte("ls -e -s /sd/gcodes")))
	_ = readFrameWithTimeout(t, c1, dec1, protocol.PTypeLoadFinish, 3*time.Second)

	// Controller #1 triggers a PTYPE_FILE_START download for a missing file -> firmware replies
	// PTYPE_FILE_CAN (0xB5), which must release OwnerTransfer back to OwnerBridge automatically.
	_, _ = c1.Write(protocol.BuildFrame(protocol.PTypeFileStart, []byte("download /sd/gcodes/does_not_exist.nc\n")))
	_ = readFrameWithTimeout(t, c1, dec1, protocol.PTypeFileCan, 3*time.Second)
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && mgr.Snapshot().Owner != machine.OwnerBridge {
		time.Sleep(15 * time.Millisecond)
	}
	if mgr.Snapshot().Owner != machine.OwnerBridge {
		t.Fatalf("expected OwnerBridge after firmware PTYPE_FILE_CAN, got %s", mgr.Snapshot().Owner)
	}

	// REST must work again immediately after transfer cancel.
	if _, err := mgr.SendMDI("version"); err != nil {
		t.Fatalf("expected REST SendMDI to succeed after transfer cancel, got %v", err)
	}

	// Regression test for P0 LIFO defer deadlock: disconnecting both clients must release
	// both slots promptly and allow a new client to connect cleanly.
	_ = c1.Close()
	_ = c2.Close()
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && srv.ClientCount() != 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if srv.ClientCount() != 0 {
		t.Fatalf("expected 0 clients after disconnect (deadlock?), got %d", srv.ClientCount())
	}

	c4 := dial()
	defer c4.Close()
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && srv.ClientCount() != 1 {
		time.Sleep(15 * time.Millisecond)
	}
	if srv.ClientCount() != 1 {
		t.Fatalf("expected new client to connect after previous disconnects, got count=%d", srv.ClientCount())
	}
}

type connTransport struct {
	c net.Conn
}

func (t *connTransport) Open(_ context.Context) error       { return nil }
func (t *connTransport) Close() error                       { return t.c.Close() }
func (t *connTransport) Read(p []byte) (int, error)         { return t.c.Read(p) }
func (t *connTransport) Write(p []byte) (int, error)        { return t.c.Write(p) }
func (t *connTransport) SetReadDeadline(d time.Time) error  { return t.c.SetReadDeadline(d) }
func (t *connTransport) Address() string                    { return "pipe://test" }

func TestMultiplexConfigStreamSlidingDeadlineAndTransferRaces(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()

	// Start a minimal mock peer on serverConn speaking Makera frames.
	estopSeen := make(chan struct{}, 1)
	go func() {
		dec := protocol.NewFrameDecoder()
		buf := make([]byte, 4096)
		for {
			n, err := serverConn.Read(buf)
			if err != nil {
				return
			}
			for _, f := range dec.Feed(buf[:n]) {
				switch f.Type {
				case protocol.PTypeCtrlSingle:
					if len(f.Payload) == 1 && f.Payload[0] == 0x18 {
						select {
						case estopSeen <- struct{}{}:
						default:
						}
					} else if len(f.Payload) == 1 && f.Payload[0] == '?' {
						_, _ = serverConn.Write(protocol.BuildFrame(protocol.PTypeStatusRes, []byte("<Idle|MPos:0.000,0.000,0.000|WPos:0.000,0.000,0.000>\r\n")))
					}
				case protocol.PTypeCtrlMulti:
					cmd := strings.TrimSpace(string(f.Payload))
					if strings.HasPrefix(cmd, "config-get-all") {
						// Emit 5 chunks spaced 90ms apart (360ms total > old 200ms truncation bug),
						// ending with a raw unframed EOT (0x04) like real firmware.
						for i := 0; i < 5; i++ {
							line := "k" + string(rune('0'+i)) + " v\r\n"
							_, _ = serverConn.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte(line)))
							if i < 4 {
								time.Sleep(90 * time.Millisecond)
							}
						}
						_, _ = serverConn.Write([]byte{0x04})
					} else if cmd == "version" {
						_, _ = serverConn.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("version = 2.3.1c-ctrlprio\r\n")))
					}
				case protocol.PTypeFileStart:
					_, _ = serverConn.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte("deadbeef\n")))
				case protocol.PTypeFileCan:
					go func() {
						time.Sleep(80 * time.Millisecond)
						_, _ = serverConn.Write(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("Info: Transfer canceled!\r\n")))
					}()
				}
			}
		}
	}()

	tr := &connTransport{c: clientConn}
	mgr := machine.NewManager(tr, true)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer mgr.Close()

	// 1. config-get-all stream longer than 200ms must deliver all 5 lines intact.
	frames, err := mgr.RelayConfigStreamCommand(
		protocol.BuildFrame(protocol.PTypeCtrlMulti, []byte("config-get-all -e")),
		3*time.Second,
	)
	if err != nil {
		t.Fatalf("RelayConfigStreamCommand: %v", err)
	}
	if len(frames) != 5 {
		t.Fatalf("expected all 5 config chunks across sliding deadline, got %d", len(frames))
	}

	// 2. Start multiplex relay with 2 clients for transfer busy + E-Stop + client cancel tests.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv := relay.NewServer(mgr, addr, "TestMuxRace", "", 0)
	srv.SetMode(relay.ModeMultiplex, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Run(ctx) }()

	dial := func() net.Conn {
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if c, derr := net.DialTimeout("tcp", addr, 100*time.Millisecond); derr == nil {
				return c
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("dial failed")
		return nil
	}

	c1 := dial()
	defer c1.Close()
	c2 := dial()
	defer c2.Close()
	dec1 := protocol.NewFrameDecoder()
	dec2 := protocol.NewFrameDecoder()

	// Client 1 starts a transfer and stays in it (peer replies PTYPE_FILE_MD5, not end).
	_, _ = c1.Write(protocol.BuildFrame(protocol.PTypeFileStart, []byte("upload /sd/gcodes/a.nc\n")))
	_ = readFrameWithTimeout(t, c1, dec1, protocol.PTypeFileMD5, 2*time.Second)

	// Client 2 tries PTYPE_FILE_START during Client 1's transfer -> must receive PTYPE_FILE_CAN.
	_, _ = c2.Write(protocol.BuildFrame(protocol.PTypeFileStart, []byte("upload /sd/gcodes/b.nc\n")))
	_ = readFrameWithTimeout(t, c2, dec2, protocol.PTypeFileCan, 2*time.Second)

	// E-Stop (0x18) from Client 2 MUST bypass the active transfer immediately.
	_, _ = c2.Write(protocol.BuildFrame(protocol.PTypeCtrlSingle, []byte{0x18}))
	select {
	case <-estopSeen:
	case <-time.After(1 * time.Second):
		t.Fatalf("expected E-Stop (0x18) to bypass active transfer immediately")
	}

	// Client 1 cancels its transfer and immediately queues `version`; commandWorker must wait
	// for the cancel teardown and succeed instead of returning ErrBusyXfer.
	fr1 := newFrameConnReader(c1)
	fr1.dec = dec1
	_, _ = c1.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
	_, _ = c1.Write(protocol.BuildFrame(protocol.PTypeCtrlMulti, []byte("version")))
	verDeadline := time.Now().Add(3 * time.Second)
	gotVersion := false
	for time.Now().Before(verDeadline) {
		f := fr1.readType(t, protocol.PTypeNormalInfo, time.Until(verDeadline))
		msg := strings.TrimSpace(string(f.Payload))
		low := strings.ToLower(msg)
		if strings.Contains(low, "busy") || strings.Contains(low, "error") {
			t.Fatalf("expected clean version reply after cancel teardown, got %q", msg)
		}
		if strings.Contains(msg, "version = 2.3.1c-ctrlprio") {
			gotVersion = true
			break
		}
	}
	if !gotVersion {
		t.Fatalf("timed out waiting for version reply after cancel teardown")
	}
}

func TestMultiplexEndToEndXmodemUploadAndDownload(t *testing.T) {
	mk, err := mock.StartCarveraServer("2.3.1c-ctrlprio")
	if err != nil {
		t.Fatalf("start mock: %v", err)
	}
	defer mk.Close()

	tr := transport.NewTCPTransport("tcp://" + mk.Addr())
	mgr := machine.NewManager(tr, true)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer mgr.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv := relay.NewServer(mgr, addr, "TestMuxXmodem", "", 0)
	srv.SetMode(relay.ModeMultiplex, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Run(ctx) }()

	var conn net.Conn
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		if c, derr := net.DialTimeout("tcp", addr, 100*time.Millisecond); derr == nil {
			conn = c
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if conn == nil {
		t.Fatalf("dial multiplex relay failed")
	}
	defer conn.Close()

	// Upload with real xmodem.SendFramed — pipelines PTYPE_FILE_START + PTYPE_FILE_MD5
	// back-to-back in the same burst, directly verifying Bug #1 does not occur.
	payload := bytes.Repeat([]byte("G1 X10 Y20 F500\n"), 80) // > 2 chunks (1280 bytes)
	if _, err := conn.Write(protocol.BuildFrame(protocol.PTypeFileStart, []byte("upload /sd/gcodes/mux_e2e.nc\n"))); err != nil {
		t.Fatalf("write upload start: %v", err)
	}
	upMD5, err := xmodem.SendFramed(conn, payload, nil)
	if err != nil {
		t.Fatalf("xmodem.SendFramed over multiplex relay failed: %v", err)
	}
	if upMD5 == "" {
		t.Fatalf("expected non-empty upload md5")
	}

	// Ownership must return to OwnerBridge cleanly after upload completes.
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && mgr.Snapshot().Owner != machine.OwnerBridge {
		time.Sleep(15 * time.Millisecond)
	}
	if mgr.Snapshot().Owner != machine.OwnerBridge {
		t.Fatalf("expected OwnerBridge after upload, got %s", mgr.Snapshot().Owner)
	}

	// Download back immediately over the same multiplexed connection.
	if _, err := conn.Write(protocol.BuildFrame(protocol.PTypeFileStart, []byte("download /sd/gcodes/mux_e2e.nc\n"))); err != nil {
		t.Fatalf("write download start: %v", err)
	}
	var got bytes.Buffer
	n, downMD5, err := xmodem.RecvFramed(conn, &got, nil)
	if err != nil {
		t.Fatalf("xmodem.RecvFramed over multiplex relay failed: %v", err)
	}
	if n != len(payload) || !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("downloaded payload mismatch: got %d bytes, want %d bytes", n, len(payload))
	}
	if downMD5 != upMD5 {
		t.Fatalf("md5 mismatch: upload=%s download=%s", upMD5, downMD5)
	}
	dl = time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) && mgr.Snapshot().Owner != machine.OwnerBridge {
		time.Sleep(15 * time.Millisecond)
	}
	if mgr.Snapshot().Owner != machine.OwnerBridge {
		t.Fatalf("expected OwnerBridge after download, got %s", mgr.Snapshot().Owner)
	}

	// REST must stay healthy immediately after upload + download.
	if _, err := mgr.SendMDI("version"); err != nil {
		t.Fatalf("expected REST SendMDI to succeed after E2E XMODEM transfers, got %v", err)
	}
}
