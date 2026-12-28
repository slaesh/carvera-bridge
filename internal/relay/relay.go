package relay

import (
	"context"
	"fmt"
	"io"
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
	tr, release, err := s.mgr.AcquireForRelay()
	if err != nil {
		return
	}
	defer release()
	s.clients.Add(1)
	defer s.clients.Add(-1)

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(tr, conn)
		done <- struct{}{}
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			_ = tr.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			n, rerr := tr.Read(buf)
			if n > 0 {
				if _, werr := conn.Write(buf[:n]); werr != nil {
					break
				}
			}
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					continue
				}
				break
			}
		}
		done <- struct{}{}
	}()
	<-done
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
			msg := fmt.Sprintf("%s,%s,2222,%d", s.beaconName, s.advertiseIP, busy)
			_, _ = conn.Write([]byte(msg))
		}
	}
}
