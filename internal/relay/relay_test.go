package relay_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/mock"
	"github.com/slaesh/carvera-bridge/internal/relay"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

func TestRelayOwnershipAndRelease(t *testing.T) {
	mk, err := mock.StartCarveraServer("2.3.1c")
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

	// Reserve a free ephemeral port for the relay.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	srv := relay.NewServer(mgr, addr, "TestRelay", "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = srv.Run(ctx)
	}()

	// Wait for relay listener.
	var conn net.Conn
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err = net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("relay dial failed: %v", err)
	}

	// Wait until ownership flips to OwnerRelay.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Snapshot().Owner == machine.OwnerRelay && srv.ClientCount() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mgr.Snapshot().Owner != machine.OwnerRelay {
		t.Fatalf("expected OwnerRelay while client connected, got %s", mgr.Snapshot().Owner)
	}
	if srv.ClientCount() != 1 {
		t.Fatalf("expected 1 client, got %d", srv.ClientCount())
	}

	// Second client must be rejected (connection closed promptly).
	conn2, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err == nil {
		_ = conn2.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		buf := make([]byte, 16)
		_, rerr := conn2.Read(buf)
		_ = conn2.Close()
		if rerr == nil {
			t.Fatalf("expected second relay client to be rejected")
		}
	}

	// Disconnecting the first client releases ownership back to the bridge.
	_ = conn.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Snapshot().Owner == machine.OwnerBridge && srv.ClientCount() == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mgr.Snapshot().Owner != machine.OwnerBridge {
		t.Fatalf("expected OwnerBridge after disconnect, got %s", mgr.Snapshot().Owner)
	}
}
