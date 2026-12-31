package relay

import (
	"context"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/protocol"
)

const (
	// ModeExclusive preserves the legacy single-client transparent TCP proxy behavior (default).
	ModeExclusive = "exclusive"
	// ModeMultiplex enables the frame-aware Makera multiplexing relay for concurrent controllers + REST.
	ModeMultiplex = "multiplex"
	// DefaultMaxClients is the default concurrent controller limit in multiplex mode.
	DefaultMaxClients = 4
)

// Server exposes a TCP :2222 proxy and UDP :3333 discovery beacon
// so desktop Carvera Controllers discover the USB-attached machine on LAN.
type Server struct {
	mgr         *machine.Manager
	tcpAddr     string
	beaconName  string
	advertiseIP string
	udpPort     int
	mode        string
	maxClients  int
	clients     atomic.Int32
}

func NewServer(mgr *machine.Manager, tcpAddr, beaconName, advertiseIP string, udpPort int) *Server {
	return &Server{
		mgr:         mgr,
		tcpAddr:     tcpAddr,
		beaconName:  beaconName,
		advertiseIP: advertiseIP,
		udpPort:     udpPort,
		mode:        ModeExclusive,
		maxClients:  DefaultMaxClients,
	}
}

// SetMode configures the relay operating mode ("exclusive" or "multiplex") and client limit.
func (s *Server) SetMode(mode string, maxClients int) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ModeMultiplex:
		s.mode = ModeMultiplex
	default:
		s.mode = ModeExclusive
	}
	if maxClients > 0 {
		s.maxClients = maxClients
	} else {
		s.maxClients = DefaultMaxClients
	}
	if s.mgr != nil {
		s.mgr.SetMultiplexRelayEnabled(s.mode == ModeMultiplex)
	}
}

// Mode returns the active relay operating mode.
func (s *Server) Mode() string { return s.mode }

func (s *Server) ClientCount() int { return int(s.clients.Load()) }

func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.tcpAddr)
	if err != nil {
		return fmt.Errorf("relay listen %s: %w", s.tcpAddr, err)
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	if s.udpPort > 0 && s.advertiseIP != "" {
		go s.beaconLoop(ctx)
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.handleClient(conn)
	}
}

func (s *Server) handleClient(conn net.Conn) {
	if s.mode == ModeMultiplex {
		s.handleMultiplexClient(conn)
		return
	}
	defer conn.Close()
	remote := conn.RemoteAddr().String()
	tr, release, err := s.mgr.AcquireForRelay()
	if err != nil {
		log.Printf("relay reject %s: %v", remote, err)
		return
	}
	defer release()
	s.clients.Add(1)
	defer s.clients.Add(-1)
	log.Printf("relay client connected: %s", remote)

	var txBytes, rxBytes atomic.Int64
	done := make(chan string, 2)
	stopStats := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		var lastTx, lastRx int64
		for {
			select {
			case <-stopStats:
				return
			case <-ticker.C:
				tx := txBytes.Load()
				rx := rxBytes.Load()
				log.Printf("relay stats %s: +tx=%dB +rx=%dB (total tx=%dB rx=%dB)", remote, tx-lastTx, rx-lastRx, tx, rx)
				lastTx, lastRx = tx, rx
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				wn, werr := tr.Write(buf[:n])
				txBytes.Add(int64(wn))
				if werr != nil {
					done <- fmt.Sprintf("client->serial write err=%v", werr)
					return
				}
			}
			if rerr != nil {
				done <- fmt.Sprintf("client->serial read err=%v", rerr)
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			_ = tr.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			n, rerr := tr.Read(buf)
			if n > 0 {
				rxBytes.Add(int64(n))
				s.mgr.ObserveRelayBytes(buf[:n])
				if _, werr := conn.Write(buf[:n]); werr != nil {
					done <- fmt.Sprintf("serial->client write err=%v", werr)
					return
				}
			}
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					continue
				}
				done <- fmt.Sprintf("serial->client read err=%v", rerr)
				return
			}
		}
	}()
	reason := <-done
	close(stopStats)
	log.Printf("relay client disconnected: %s (tx=%dB rx=%dB, %s)", remote, txBytes.Load(), rxBytes.Load(), reason)
}

func (s *Server) beaconLoop(ctx context.Context) {
	addr := &net.UDPAddr{IP: net.IPv4bcast, Port: s.udpPort}
	conn, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		return
	}
	defer conn.Close()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			busy := 0
			if s.mode == ModeMultiplex {
				if int(s.clients.Load()) >= s.maxClients {
					busy = 1
				}
			} else if s.clients.Load() > 0 {
				busy = 1
			}
			relayPort := "2222"
			if _, p, err := net.SplitHostPort(s.tcpAddr); err == nil && p != "" {
				relayPort = p
			}
			msg := fmt.Sprintf("%s,%s,%s,%d", s.beaconName, s.advertiseIP, relayPort, busy)
			_, _ = conn.Write([]byte(msg))
		}
	}
}

func (s *Server) handleMultiplexClient(conn net.Conn) {
	defer conn.Close()
	remote := conn.RemoteAddr().String()
	for {
		cur := s.clients.Load()
		if int(cur) >= s.maxClients {
			log.Printf("relay multiplex reject %s: max clients (%d) reached", remote, s.maxClients)
			return
		}
		if s.clients.CompareAndSwap(cur, cur+1) {
			break
		}
	}
	defer s.clients.Add(-1)
	log.Printf("relay multiplex client connected: %s (%d/%d)", remote, s.clients.Load(), s.maxClients)

	var writeMu sync.Mutex
	writeRaw := func(data []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err := conn.Write(data)
		return err
	}

	infoCh, unsub := s.mgr.SubscribeNormalInfo()
	defer unsub()
	stopCh := make(chan struct{})
	defer close(stopCh)

	var makeraActive atomic.Bool
	go func() {
		for {
			select {
			case <-stopCh:
				return
			case raw, ok := <-infoCh:
				if !ok {
					return
				}
				// Do not emit 0x90 broadcasts while the client is still running `echo echo\n` detection.
				if !makeraActive.Load() {
					continue
				}
				if err := writeRaw(raw); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 4096)
	var xferDone chan struct{}
	var xferWrite func([]byte) error
	var xferRelease func()
	endTransfer := func() {
		if xferDone != nil {
			close(xferDone)
			xferDone = nil
		}
		if xferRelease != nil {
			xferRelease()
			xferRelease = nil
		}
		xferWrite = nil
	}
	defer endTransfer()

	for {
		n, rerr := conn.Read(buf)
		if n > 0 {
			frames := dec.Feed(buf[:n])
			for _, f := range frames {
				makeraActive.Store(true)
				raw := protocol.BuildFrame(f.Type, f.Payload)

				// Active stateful binary transfer session (file/config/factory/streamed play).
				if xferWrite != nil {
					if err := xferWrite(raw); err != nil {
						endTransfer()
						_ = writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transfer write failed\r\n")))
						continue
					}
					if protocol.IsTransferEndType(f.Type) {
						endTransfer()
					}
					continue
				}

				if protocol.IsTransferStartType(f.Type) {
					tr, rel, err := s.mgr.AcquireForTransfer()
					if err != nil {
						_ = writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ERROR: transfer busy\r\n")))
						continue
					}
					xferRelease = rel
					xferWrite = func(b []byte) error {
						_, werr := tr.Write(b)
						return werr
					}
					xferDone = make(chan struct{})
					doneCh := xferDone
					go func() {
						rbuf := make([]byte, 4096)
						for {
							select {
							case <-doneCh:
								return
							default:
							}
							_ = tr.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
							rn, err := tr.Read(rbuf)
							if rn > 0 {
								if werr := writeRaw(rbuf[:rn]); werr != nil {
									_ = conn.Close()
									return
								}
							}
							if err != nil {
								continue
							}
						}
					}()
					if err := xferWrite(raw); err != nil {
						endTransfer()
					}
					continue
				}

				switch f.Type {
				case protocol.PTypeCtrlSingle:
					if len(f.Payload) == 0 {
						continue
					}
					ctrl := f.Payload[0]
					switch ctrl {
					case '?':
						if st, err := s.mgr.CachedStatusFrame(); err == nil {
							_ = writeRaw(st)
						}
					case '*':
						if dg, err := s.mgr.CachedDiagnoseFrame(); err == nil {
							_ = writeRaw(dg)
						}
					default:
						// Priority bypass for !, ~, 0x18 (E-Stop), 0x19, 0x1A.
						_ = s.mgr.RelayRealtime(ctrl)
					}
				case protocol.PTypeCtrlMulti:
					cmd := strings.TrimSpace(string(f.Payload))
					if protocol.IsBaudCommand(cmd) {
						// Never let a TCP controller alter the physical USB serial baud rate.
						_ = writeRaw(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte("ok\r\n")))
						continue
					}
					if protocol.IsDiagnoseCommand(cmd) {
						if dg, err := s.mgr.CachedDiagnoseFrame(); err == nil {
							_ = writeRaw(dg)
						}
						continue
					}
					if protocol.IsLoadCommand(cmd) {
						respFrames, err := s.mgr.RelayLoadCommand(raw, 2500*time.Millisecond)
						if err != nil {
							_ = writeRaw(protocol.BuildFrame(protocol.PTypeLoadError, []byte(err.Error()+"\r\n")))
							continue
						}
						for _, rf := range respFrames {
							_ = writeRaw(rf)
						}
						continue
					}
					_ = s.mgr.RelayMultiCommand(raw, 250*time.Millisecond)
				}
			}
		}
		if rerr != nil {
			log.Printf("relay multiplex client disconnected: %s (err=%v)", remote, rerr)
			return
		}
	}
}
