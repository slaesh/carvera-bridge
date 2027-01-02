package relay

import (
	"errors"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

const (
	transferIdleTimeout = 30 * time.Second
	clientDoneTimeout   = 2500 * time.Millisecond
)

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

type queuedCmd struct {
	ptype   byte
	payload []byte
	raw     []byte
}

type transferSession struct {
	tr             transport.Transport
	release        func()
	stop           chan struct{}
	stopped        chan struct{}
	released       chan struct{}
	clientDone     atomic.Bool
	clientCanceled atomic.Bool
	doneAt         atomic.Int64
}

type muxSession struct {
	srv          *Server
	conn         net.Conn
	remote       string
	writeMu      sync.Mutex
	makeraActive atomic.Bool
	inTransfer   atomic.Bool
	xferMu       sync.Mutex
	xfer         *transferSession
	releasing    chan struct{}
	closed       bool
}

func (s *Server) handleMultiplexClient(conn net.Conn) {
	defer conn.Close()
	remote := conn.RemoteAddr().String()
	if !s.tryReserveSlot() {
		log.Printf("relay multiplex reject %s: max clients (%d) reached", remote, s.maxClients)
		return
	}
	defer s.clients.Add(-1)
	log.Printf("relay multiplex client connected: %s (%d/%d)", remote, s.clients.Load(), s.maxClients)

	sess := &muxSession{srv: s, conn: conn, remote: remote}
	sess.run()
}

func (s *Server) tryReserveSlot() bool {
	for {
		cur := s.clients.Load()
		if int(cur) >= s.maxClients {
			return false
		}
		if s.clients.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (m *muxSession) writeRaw(data []byte) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	_ = m.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := m.conn.Write(data)
	return err
}

func (m *muxSession) run() {
	infoCh, unsub := m.srv.mgr.SubscribeNormalInfo()
	stopCh := make(chan struct{})
	cmdCh := make(chan queuedCmd, 64)
	workerDone := make(chan struct{})
	infoDone := make(chan struct{})

	go m.forwardNormalInfo(infoCh, stopCh, infoDone)
	go m.commandWorker(cmdCh, stopCh, workerDone)

	// Single ordered teardown (avoids LIFO defer deadlock and startTransfer leak):
	// 1. Signal workers to stop
	// 2. Mark session closed and end any active transfer (unblocks commandWorker on opMu)
	// 3. Wait for both goroutines to exit
	// 4. End any transfer that could have raced into completion (defense-in-depth)
	// 5. Unsubscribe from normal-info broadcasts
	defer func() {
		close(stopCh)
		m.markClosedAndEndTransfer()
		<-workerDone
		m.endTransfer()
		<-infoDone
		unsub()
	}()

	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 4096)
	for {
		n, err := m.conn.Read(buf)
		if n > 0 {
			for _, f := range dec.Feed(buf[:n]) {
				m.handleFrame(f, cmdCh)
			}
		}
		if err != nil {
			log.Printf("relay multiplex client disconnected: %s (err=%v)", m.remote, err)
			return
		}
	}
}

func (m *muxSession) forwardNormalInfo(infoCh <-chan []byte, stopCh <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-stopCh:
			return
		case raw, ok := <-infoCh:
			if !ok {
				return
			}
			// Suppress 0x90 broadcasts while probing (`echo echo\n`) or during an active binary transfer.
			if !m.makeraActive.Load() || m.inTransfer.Load() {
				continue
			}
			if err := m.writeRaw(raw); err != nil {
				_ = m.conn.Close()
				return
			}
		}
	}
}

func (m *muxSession) commandWorker(cmdCh <-chan queuedCmd, stopCh <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-stopCh:
			return
		case cmd := <-cmdCh:
			if m.forwardTransferIfActive(cmd.ptype, cmd.raw) {
				continue
			}
			// If this session's previous transfer is finishing (after client PTYPE_FILE_CAN/END),
			// wait briefly for it to detach so the follow-up command doesn't hit ErrBusyXfer.
			m.waitClientDoneTransfer(stopCh)
			if protocol.IsTransferStartType(cmd.ptype) {
				m.startTransfer(cmd.ptype, cmd.raw)
			} else if cmd.ptype == protocol.PTypeCtrlMulti {
				m.handleCtrlMulti(cmd.payload, cmd.raw)
			}
		}
	}
}

func (m *muxSession) waitClientDoneTransfer(stopCh <-chan struct{}) {
	deadline := time.Now().Add(clientDoneTimeout + 500*time.Millisecond)
	for time.Now().Before(deadline) {
		m.xferMu.Lock()
		xs := m.xfer
		relCh := m.releasing
		waiting := xs != nil && xs.clientDone.Load()
		m.xferMu.Unlock()
		if relCh != nil {
			select {
			case <-stopCh:
				return
			case <-relCh:
				continue
			case <-time.After(time.Until(deadline)):
				return
			}
		}
		if !waiting {
			return
		}
		select {
		case <-stopCh:
			return
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (m *muxSession) handleFrame(f protocol.Frame, cmdCh chan<- queuedCmd) {
	m.makeraActive.Store(true)
	raw := protocol.BuildFrame(f.Type, f.Payload)

	// Always handle realtime control frames (0xA1) immediately in the reader loop so
	// E-Stop (0x18) and Pause (!) can never be blocked behind opMu or a queued command.
	if f.Type == protocol.PTypeCtrlSingle {
		m.handleCtrlSingle(f.Payload)
		return
	}

	// Route all non-realtime frames (PTYPE_CTRL_MULTI, PTYPE_FILE_START, and 0xB1..0xB6)
	// strictly FIFO through cmdCh so pipelined PTYPE_FILE_MD5 after PTYPE_FILE_START is
	// never dropped, mkdir + upload never reorder, and the reader loop never blocks on I/O.
	select {
	case cmdCh <- queuedCmd{ptype: f.Type, payload: f.Payload, raw: raw}:
	default:
		if f.Type == protocol.PTypeFileStart {
			_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeFileCan, []byte("queue full\r\n")))
		}
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: command queue full\r\n")))
	}
}

func (m *muxSession) handleCtrlSingle(payload []byte) {
	if len(payload) == 0 {
		return
	}
	ctrl := payload[0]
	switch ctrl {
	case '?':
		if st, err := m.srv.mgr.CachedStatusFrame(false); err == nil {
			_ = m.writeRaw(st)
		}
	case '*':
		if dg, err := m.srv.mgr.CachedDiagnoseFrame(false); err == nil {
			_ = m.writeRaw(dg)
		}
	default:
		// Priority bypass for !, ~, 0x18 (E-Stop), 0x19, 0x1A.
		_ = m.srv.mgr.RelayRealtime(ctrl)
	}
}

func (m *muxSession) handleCtrlMulti(payload, raw []byte) {
	cmd := strings.TrimSpace(string(payload))
	if protocol.IsBaudCommand(cmd) {
		// Never let a TCP controller alter the physical USB serial baud rate.
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\r\n")))
		return
	}
	if protocol.IsDiagnoseCommand(cmd) {
		if dg, err := m.srv.mgr.CachedDiagnoseFrame(true); err == nil {
			_ = m.writeRaw(dg)
		}
		return
	}
	if protocol.IsConfigGetAllCommand(cmd) {
		respFrames, err := m.srv.mgr.RelayConfigStreamCommand(raw, 4000*time.Millisecond)
		if err != nil {
			_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: "+err.Error()+"\r\n")))
			return
		}
		for _, rf := range respFrames {
			_ = m.writeRaw(rf)
		}
		return
	}
	if protocol.IsLoadCommand(cmd) {
		respFrames, err := m.srv.mgr.RelayLoadCommand(raw, 2500*time.Millisecond)
		if err != nil {
			_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeLoadError, []byte(err.Error()+"\r\n")))
			return
		}
		for _, rf := range respFrames {
			_ = m.writeRaw(rf)
		}
		return
	}
	if err := m.srv.mgr.RelayMultiCommand(raw, 250*time.Millisecond); err != nil {
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: "+err.Error()+"\r\n")))
	}
}

func (m *muxSession) isClosed() bool {
	m.xferMu.Lock()
	c := m.closed
	m.xferMu.Unlock()
	return c
}

func (m *muxSession) startTransfer(ptype byte, raw []byte) {
	if m.isClosed() {
		return
	}
	tr, rel, err := m.srv.mgr.TryAcquireForTransfer()
	if err != nil {
		if ptype == protocol.PTypeFileStart {
			_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeFileCan, []byte(err.Error()+"\r\n")))
		}
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: "+err.Error()+"\r\n")))
		return
	}
	xs := &transferSession{
		tr:       tr,
		release:  rel,
		stop:     make(chan struct{}),
		stopped:  make(chan struct{}),
		released: make(chan struct{}),
	}
	m.xferMu.Lock()
	if m.closed {
		m.xferMu.Unlock()
		rel()
		return
	}
	m.xfer = xs
	m.inTransfer.Store(true)
	m.xferMu.Unlock()

	go m.readTransferLoop(xs)
	if _, err := tr.Write(raw); err != nil {
		m.endTransfer()
		if ptype == protocol.PTypeFileStart {
			_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeFileCan, []byte("transfer start failed\r\n")))
		}
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transfer start failed\r\n")))
	}
}

func isTransferDataType(ptype byte) bool {
	switch ptype {
	case protocol.PTypeFileMD5,
		protocol.PTypeFileView,
		protocol.PTypeFileData,
		protocol.PTypeFileEnd,
		protocol.PTypeFileCan,
		protocol.PTypeFileRetry:
		return true
	default:
		return false
	}
}

func (m *muxSession) forwardTransferIfActive(ptype byte, raw []byte) bool {
	m.xferMu.Lock()
	xs := m.xfer
	if xs == nil {
		m.xferMu.Unlock()
		return false
	}
	if !isTransferDataType(ptype) {
		if xs.clientDone.Load() && (ptype == protocol.PTypeCtrlMulti || protocol.IsTransferStartType(ptype)) {
			m.xferMu.Unlock()
			return false
		}
		m.xferMu.Unlock()
		if protocol.IsTransferStartType(ptype) {
			_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeFileCan, []byte("busy\r\n")))
		}
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transport busy with file transfer\r\n")))
		return true
	}
	if ptype == protocol.PTypeFileCan {
		xs.doneAt.CompareAndSwap(0, time.Now().UnixNano())
		xs.clientCanceled.Store(true)
		xs.clientDone.Store(true)
	} else if ptype == protocol.PTypeFileEnd {
		xs.doneAt.CompareAndSwap(0, time.Now().UnixNano())
		xs.clientDone.Store(true)
	}
	tr := xs.tr
	m.xferMu.Unlock()

	if _, err := tr.Write(raw); err != nil {
		m.endTransfer()
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeFileCan, []byte("transfer write failed\r\n")))
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transfer write failed\r\n")))
	}
	return true
}

func (m *muxSession) readTransferLoop(xs *transferSession) {
	defer close(xs.stopped)
	dec := protocol.NewFrameDecoder()
	rbuf := make([]byte, 4096)
	lastActivity := time.Now()
	for {
		select {
		case <-xs.stop:
			return
		default:
		}
		_ = xs.tr.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := xs.tr.Read(rbuf)
		if n > 0 {
			lastActivity = time.Now()
			for _, f := range dec.Feed(rbuf[:n]) {
				out := protocol.BuildFrame(f.Type, f.Payload)
				if protocol.IsTransferEndType(f.Type) || (xs.clientCanceled.Load() && f.Type == protocol.PTypeNormalInfo) {
					// Detach and release ownership/opMu BEFORE forwarding the terminal frame so
					// the client's very next command sees OwnerBridge and a free transport.
					m.detachAndReleaseTransfer(xs)
					if werr := m.writeRaw(out); werr != nil {
						_ = m.conn.Close()
					}
					return
				}
				if werr := m.writeRaw(out); werr != nil {
					_ = m.conn.Close()
					m.detachAndReleaseTransfer(xs)
					return
				}
			}
		}
		if err != nil {
			if isTimeoutErr(err) {
				if xs.clientDone.Load() {
					dAt := xs.doneAt.Load()
					if dAt > 0 && time.Since(time.Unix(0, dAt)) >= clientDoneTimeout {
						m.detachAndReleaseTransfer(xs)
						return
					}
					continue
				}
				if time.Since(lastActivity) >= transferIdleTimeout {
					_, _ = xs.tr.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
					m.detachAndReleaseTransfer(xs)
					_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeFileCan, []byte("idle timeout\r\n")))
					return
				}
				continue
			}
			m.detachAndReleaseTransfer(xs)
			return
		}
	}
}

func (m *muxSession) detachAndReleaseTransfer(xs *transferSession) {
	m.xferMu.Lock()
	if m.xfer != xs {
		m.xferMu.Unlock()
		return
	}
	m.xfer = nil
	m.inTransfer.Store(false)
	m.releasing = xs.released
	m.xferMu.Unlock()

	xs.release()
	close(xs.released)

	m.xferMu.Lock()
	if m.releasing == xs.released {
		m.releasing = nil
	}
	m.xferMu.Unlock()
}

func (m *muxSession) markClosedAndEndTransfer() {
	m.stopTransfer(true)
}

func (m *muxSession) endTransfer() {
	m.stopTransfer(false)
}

func (m *muxSession) stopTransfer(markClosed bool) {
	m.xferMu.Lock()
	if markClosed {
		m.closed = true
	}
	xs := m.xfer
	if xs == nil {
		m.xferMu.Unlock()
		return
	}
	m.xfer = nil
	m.inTransfer.Store(false)
	m.releasing = xs.released
	m.xferMu.Unlock()

	close(xs.stop)
	<-xs.stopped
	if !xs.clientDone.Load() && !xs.clientCanceled.Load() {
		_, _ = xs.tr.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
	}
	xs.release()
	close(xs.released)

	m.xferMu.Lock()
	if m.releasing == xs.released {
		m.releasing = nil
	}
	m.xferMu.Unlock()
}
