package transport

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Transport is the minimal byte-stream contract shared by USB Serial, WiFi TCP, and test pipes.
type Transport interface {
	Open(ctx context.Context) error
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	SetReadDeadline(t time.Time) error
	Close() error
	Address() string
}

// BaudSwitcher is optionally implemented by serial transports that support
// runtime baud-rate switching (e.g. Community Firmware `baud <rate>` command).
type BaudSwitcher interface {
	Baud() int
	SupportsBaud(baud int) bool
	SetBaud(baud int) error
}

// TCPTransport connects to a Carvera over WiFi TCP (default port 2222).
type TCPTransport struct {
	addr    string
	mu      sync.Mutex
	writeMu sync.Mutex
	conn    net.Conn
}

func NewTCPTransport(addr string) *TCPTransport {
	return &TCPTransport{addr: strings.TrimPrefix(strings.TrimPrefix(addr, "tcp://"), "wifi://")}
}

func (t *TCPTransport) Address() string { return "tcp://" + t.addr }

func (t *TCPTransport) Open(ctx context.Context) error {
	d := net.Dialer{Timeout: 4 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", t.addr)
	if err != nil {
		return fmt.Errorf("tcp dial %s: %w", t.addr, err)
	}
	t.mu.Lock()
	if t.conn != nil {
		_ = t.conn.Close()
	}
	t.conn = conn
	t.mu.Unlock()
	return nil
}

func (t *TCPTransport) Read(p []byte) (int, error) {
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn == nil {
		return 0, net.ErrClosed
	}
	return conn.Read(p)
}

func (t *TCPTransport) Write(p []byte) (int, error) {
	// Serialize writes so emergency abort (0x18) never interleaves mid-frame.
	t.writeMu.Lock()
	defer t.writeMu.Unlock()

	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn == nil {
		return 0, net.ErrClosed
	}
	return conn.Write(p)
}

func (t *TCPTransport) SetReadDeadline(deadline time.Time) error {
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn == nil {
		return net.ErrClosed
	}
	return conn.SetReadDeadline(deadline)
}

func (t *TCPTransport) Close() error {
	t.mu.Lock()
	conn := t.conn
	t.conn = nil
	t.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

// DiscoverUDP listens for one Carvera UDP broadcast beacon on port 3333.
func DiscoverUDP(ctx context.Context, timeout time.Duration) (name, ip string, port int, err error) {
	pc, err := net.ListenPacket("udp4", ":3333")
	if err != nil {
		return "", "", 0, err
	}
	defer pc.Close()
	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = pc.SetReadDeadline(deadline)
	buf := make([]byte, 512)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		return "", "", 0, err
	}
	parts := strings.Split(strings.TrimSpace(string(buf[:n])), ",")
	if len(parts) < 3 {
		return "", "", 0, fmt.Errorf("invalid beacon: %q", string(buf[:n]))
	}
	var p int
	_, err = fmt.Sscanf(parts[2], "%d", &p)
	if err != nil {
		return "", "", 0, fmt.Errorf("invalid beacon port: %q", parts[2])
	}
	return parts[0], parts[1], p, nil
}
