package relay

import (
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

type transferSession struct {
	tr      transport.Transport
	release func()
	done    chan struct{}
}

type muxSession struct {
	srv          *Server
	conn         net.Conn
	remote       string
	writeMu      sync.Mutex
	makeraActive atomic.Bool
	xfer         *transferSession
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
	_, err := m.conn.Write(data)
	return err
}

func (m *muxSession) run() {
	infoCh, unsub := m.srv.mgr.SubscribeNormalInfo()
	defer unsub()

	stopCh := make(chan struct{})
	defer close(stopCh)
	defer m.endTransfer()

	go m.forwardNormalInfo(infoCh, stopCh)

	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 4096)
	for {
		n, err := m.conn.Read(buf)
		if n > 0 {
			for _, f := range dec.Feed(buf[:n]) {
				m.handleFrame(f)
			}
		}
		if err != nil {
			log.Printf("relay multiplex client disconnected: %s (err=%v)", m.remote, err)
			return
		}
	}
}

func (m *muxSession) forwardNormalInfo(infoCh <-chan []byte, stopCh <-chan struct{}) {
	for {
		select {
		case <-stopCh:
			return
		case raw, ok := <-infoCh:
			if !ok {
				return
			}
			// Suppress 0x90 broadcasts while the client runs `echo echo\n` detection.
			if !m.makeraActive.Load() {
				continue
			}
			if err := m.writeRaw(raw); err != nil {
				_ = m.conn.Close()
				return
			}
		}
	}
}

func (m *muxSession) handleFrame(f protocol.Frame) {
	m.makeraActive.Store(true)
	raw := protocol.BuildFrame(f.Type, f.Payload)

	if m.xfer != nil {
		m.forwardTransfer(f, raw)
		return
	}
	if protocol.IsTransferStartType(f.Type) {
		m.startTransfer(raw)
		return
	}

	switch f.Type {
	case protocol.PTypeCtrlSingle:
		m.handleCtrlSingle(f.Payload)
	case protocol.PTypeCtrlMulti:
		m.handleCtrlMulti(f.Payload, raw)
	}
}

func (m *muxSession) handleCtrlSingle(payload []byte) {
	if len(payload) == 0 {
		return
	}
	ctrl := payload[0]
	switch ctrl {
	case '?':
		if st, err := m.srv.mgr.CachedStatusFrame(); err == nil {
			_ = m.writeRaw(st)
		}
	case '*':
		if dg, err := m.srv.mgr.CachedDiagnoseFrame(); err == nil {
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
		if dg, err := m.srv.mgr.CachedDiagnoseFrame(); err == nil {
			_ = m.writeRaw(dg)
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
	_ = m.srv.mgr.RelayMultiCommand(raw, 250*time.Millisecond)
}

func (m *muxSession) startTransfer(raw []byte) {
	tr, rel, err := m.srv.mgr.AcquireForTransfer()
	if err != nil {
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transfer busy\r\n")))
		return
	}
	done := make(chan struct{})
	m.xfer = &transferSession{tr: tr, release: rel, done: done}
	go m.readTransferLoop(tr, done)
	if _, err := tr.Write(raw); err != nil {
		m.endTransfer()
	}
}

func (m *muxSession) forwardTransfer(f protocol.Frame, raw []byte) {
	if _, err := m.xfer.tr.Write(raw); err != nil {
		m.endTransfer()
		_ = m.writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transfer write failed\r\n")))
		return
	}
	if protocol.IsTransferEndType(f.Type) {
		m.endTransfer()
	}
}

func (m *muxSession) readTransferLoop(tr transport.Transport, done <-chan struct{}) {
	rbuf := make([]byte, 4096)
	for {
		select {
		case <-done:
			return
		default:
		}
		_ = tr.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, err := tr.Read(rbuf)
		if n > 0 {
			if werr := m.writeRaw(rbuf[:n]); werr != nil {
				_ = m.conn.Close()
				return
			}
		}
		if err != nil {
			continue
		}
	}
}

func (m *muxSession) endTransfer() {
	if m.xfer == nil {
		return
	}
	close(m.xfer.done)
	m.xfer.release()
	m.xfer = nil
}
