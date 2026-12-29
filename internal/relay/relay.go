package relay

import (
	"context"
	"fmt"
	"log"
	"net"
	"sync/atomic"
	"time"

	"github.com/slaesh/carvera-bridge/internal/machine"
)

// Server exposes a transparent TCP :2222 proxy and UDP :3333 discovery beacon
// so desktop Carvera Controllers discover the USB-attached machine on LAN.
type Server struct {
	mgr         *machine.Manager
	tcpAddr     string
	beaconName  string
	advertiseIP string
	udpPort     int
	clients     atomic.Int32
}

func NewServer(mgr *machine.Manager, tcpAddr, beaconName, advertiseIP string, udpPort int) *Server {
	return &Server{
		mgr:         mgr,
		tcpAddr:     tcpAddr,
		beaconName:  beaconName,
		advertiseIP: advertiseIP,
		udpPort:     udpPort,
	}
}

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
			if s.clients.Load() > 0 {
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
