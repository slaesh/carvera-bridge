package machine

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
)

type fakeBaudTransport struct {
	mu           sync.Mutex
	baud         int
	fwMode       string // "ok", "reject", "silent-after-switch"
	parser       *protocol.FrameDecoder
	rxBuf        []byte
	deadline     time.Time
	baudHistory  []int
	switchTarget int
}

func newFakeBaudTransport(fwMode string) *fakeBaudTransport {
	return &fakeBaudTransport{
		baud:   115200,
		fwMode: fwMode,
		parser: protocol.NewFrameDecoder(),
	}
}

func (f *fakeBaudTransport) Open(context.Context) error {
	f.mu.Lock()
	f.baud = 115200
	f.baudHistory = []int{115200}
	f.mu.Unlock()
	return nil
}

func (f *fakeBaudTransport) Address() string { return fmt.Sprintf("serial:///dev/fake?baud=%d", f.Baud()) }
func (f *fakeBaudTransport) Close() error    { return nil }

func (f *fakeBaudTransport) Baud() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.baud
}

func (f *fakeBaudTransport) SupportsBaud(baud int) bool {
	return baud == 115200 || baud == 921600 || baud == 1500000
}

func (f *fakeBaudTransport) SetBaud(baud int) error {
	f.mu.Lock()
	f.baud = baud
	f.baudHistory = append(f.baudHistory, baud)
	f.mu.Unlock()
	return nil
}

func (f *fakeBaudTransport) SetReadDeadline(t time.Time) error {
	f.mu.Lock()
	f.deadline = t
	f.mu.Unlock()
	return nil
}

func (f *fakeBaudTransport) queueLine(line string) {
	ptype := protocol.PTypeNormalInfo
	if strings.HasPrefix(line, "<") {
		ptype = protocol.PTypeStatusRes
	}
	frame := protocol.BuildFrame(ptype, []byte(line+"\n"))
	f.rxBuf = append(f.rxBuf, frame...)
}

func (f *fakeBaudTransport) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	frames := f.parser.Feed(p)
	for _, fr := range frames {
		switch fr.Type {
		case protocol.PTypeCtrlMulti:
			cmd := strings.TrimSpace(string(fr.Payload))
			if cmd == "version" {
				f.queueLine("version = community-v2.1.0")
			} else if strings.HasPrefix(cmd, "baud ") {
				switch f.fwMode {
				case "ok":
					var b int
					_, _ = fmt.Sscanf(cmd, "baud %d", &b)
					f.switchTarget = b
					f.queueLine("ok")
				case "corrupted-ok":
					var b int
					_, _ = fmt.Sscanf(cmd, "baud %d", &b)
					f.switchTarget = b
					// Simulate UART baud register switching mid-TX so no valid "ok" frame arrives.
				case "silent-after-switch":
					var b int
					_, _ = fmt.Sscanf(cmd, "baud %d", &b)
					f.switchTarget = b
					f.queueLine("ok")
				case "reject":
					f.queueLine("error:Unknown command")
				}
			}
		case protocol.PTypeCtrlSingle:
			if len(fr.Payload) == 1 && fr.Payload[0] == '?' {
				if f.fwMode == "silent-after-switch" && f.baud == f.switchTarget {
					continue
				}
				f.queueLine("<Idle|MPos:0.000,0.000,0.000|WPos:0.000,0.000,0.000|F:0.0>")
			}
		}
	}
	return len(p), nil
}

func (f *fakeBaudTransport) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.rxBuf) == 0 {
		if !f.deadline.IsZero() && time.Now().Before(f.deadline) {
			f.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			f.mu.Lock()
		}
		if len(f.rxBuf) == 0 {
			return 0, io.EOF
		}
	}
	n := copy(p, f.rxBuf)
	f.rxBuf = f.rxBuf[n:]
	return n, nil
}

func TestConnectNegotiateBaudSuccess(t *testing.T) {
	tr := newFakeBaudTransport("ok")
	mgr := NewManager(tr, true)
	mgr.SetTargetBaud(1500000)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	if got := mgr.CurrentBaud(); got != 1500000 {
		t.Fatalf("expected baud 1500000, got %d", got)
	}
}

func TestConnectNegotiateBaudRejectStaysDefault(t *testing.T) {
	tr := newFakeBaudTransport("reject")
	mgr := NewManager(tr, true)
	mgr.SetTargetBaud(1500000)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	if got := mgr.CurrentBaud(); got != 115200 {
		t.Fatalf("expected baud 115200 after reject, got %d", got)
	}
}

func TestConnectNegotiateBaudCorruptedOkStillUpgrades(t *testing.T) {
	tr := newFakeBaudTransport("corrupted-ok")
	mgr := NewManager(tr, true)
	mgr.SetTargetBaud(1500000)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	if got := mgr.CurrentBaud(); got != 1500000 {
		t.Fatalf("expected baud 1500000 even without ok frame, got %d", got)
	}
}

func TestConnectNegotiateBaudSilentReverts(t *testing.T) {
	tr := newFakeBaudTransport("silent-after-switch")
	mgr := NewManager(tr, true)
	mgr.SetTargetBaud(1500000)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect failed: %v", err)
	}
	if got := mgr.CurrentBaud(); got != 115200 {
		t.Fatalf("expected baud revert to 115200, got %d", got)
	}
}
