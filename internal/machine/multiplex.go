package machine

import (
	"errors"
	"net"
	"os"
	"strings"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/transport"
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

// SetFeatureOverrides sets explicit ENV/CLI feature overrides (e.g. from CARVERA_FEATURES).
func (m *Manager) SetFeatureOverrides(overrides map[string]FeatureOverride) {
	m.mu.Lock()
	m.featureOverrides = overrides
	m.mu.Unlock()
}

// SetMultiplexRelayEnabled records whether the relay server runs in multiplex mode.
func (m *Manager) SetMultiplexRelayEnabled(enabled bool) {
	m.mu.Lock()
	m.multiplexRelayEnabled = enabled
	m.mu.Unlock()
}

// Features evaluates the active feature-flag matrix for the connected firmware and overrides.
func (m *Manager) Features() map[string]FeatureStatus {
	m.mu.Lock()
	fw := m.fwVer
	ov := m.featureOverrides
	mux := m.multiplexRelayEnabled
	m.mu.Unlock()
	return EvaluateFeatures(fw, ov, mux)
}

// FeatureEnabled is a convenience helper returning whether a named feature flag is active.
func (m *Manager) FeatureEnabled(name string) bool {
	return m.Features()[name].Enabled
}

func (m *Manager) isFeatureExplicitlyDisabled(name string) bool {
	m.mu.Lock()
	ov, ok := m.featureOverrides[name]
	m.mu.Unlock()
	return ok && ov == OverrideOff
}

// SubscribeNormalInfo registers a channel receiving raw PTYPE_NORMAL_INFO (0x90) frames
// broadcast to multiplexed relay clients.
func (m *Manager) SubscribeNormalInfo() (<-chan []byte, func()) {
	ch := make(chan []byte, 32)
	m.mu.Lock()
	if m.normalInfoSubs == nil {
		m.normalInfoSubs = make(map[chan []byte]struct{})
	}
	m.normalInfoSubs[ch] = struct{}{}
	m.mu.Unlock()
	unsub := func() {
		m.mu.Lock()
		if _, ok := m.normalInfoSubs[ch]; ok {
			delete(m.normalInfoSubs, ch)
			close(ch)
		}
		m.mu.Unlock()
	}
	return ch, unsub
}

func (m *Manager) broadcastNormalInfo(rawFrame []byte) {
	cp := make([]byte, len(rawFrame))
	copy(cp, rawFrame)
	m.mu.Lock()
	for ch := range m.normalInfoSubs {
		select {
		case ch <- cp:
		default:
			// Drop on slow consumer so other clients and the bridge never stall.
		}
	}
	m.mu.Unlock()
}

// CachedStatusFrame returns the latest raw PTYPE_STATUS_RES (0x81) frame from cache.
// Returns ErrNotConn immediately if disconnected so clients never see stale Idle frames.
func (m *Manager) CachedStatusFrame(allowPoll bool) ([]byte, error) {
	m.mu.Lock()
	conn := m.connected
	frame := m.statusRawFrame
	m.mu.Unlock()
	if !conn {
		return nil, ErrNotConn
	}
	if len(frame) > 0 {
		out := make([]byte, len(frame))
		copy(out, frame)
		return out, nil
	}
	if !allowPoll {
		return nil, ErrNotConn
	}
	if err := m.PollStatus(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	frame = m.statusRawFrame
	m.mu.Unlock()
	if len(frame) == 0 {
		return nil, ErrNotConn
	}
	out := make([]byte, len(frame))
	copy(out, frame)
	return out, nil
}

// CachedDiagnoseFrame returns the latest raw PTYPE_DIAG_RES (0x82) frame from cache
// without blocking the caller on UART I/O.
func (m *Manager) CachedDiagnoseFrame(allowPoll bool) ([]byte, error) {
	m.mu.Lock()
	conn := m.connected
	frame := m.diagRawFrame
	m.mu.Unlock()
	if !conn {
		return nil, ErrNotConn
	}
	if len(frame) > 0 {
		out := make([]byte, len(frame))
		copy(out, frame)
		return out, nil
	}
	if !allowPoll {
		return nil, ErrNotConn
	}
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if m.opMu.TryLock() {
		m.pollDiagnoseLocked()
		m.opMu.Unlock()
	}
	m.mu.Lock()
	frame = m.diagRawFrame
	m.mu.Unlock()
	if len(frame) == 0 {
		return nil, ErrNotConn
	}
	out := make([]byte, len(frame))
	copy(out, frame)
	return out, nil
}

// RelayRealtime writes a single-byte realtime control frame (0xA1: !, ~, 0x18, 0x19, 0x1A)
// directly to the transport, bypassing opMu so E-Stop (0x18) never stalls.
// During an active binary transfer only E-Stop (0x18) is forwarded to avoid corrupting XMODEM.
func (m *Manager) RelayRealtime(ctrl byte) error {
	m.mu.Lock()
	conn := m.connected
	owner := m.owner
	frame := m.session.EncodeRealtime(ctrl)
	m.mu.Unlock()
	if !conn {
		return ErrNotConn
	}
	if owner == OwnerRelay {
		return ErrBusyRelay
	}
	if owner == OwnerTransfer && ctrl != 0x18 {
		return ErrBusyXfer
	}
	_, err := m.tr.Write(frame)
	return err
}

// RelayLoadCommand forwards a raw Makera load command frame (ls, rm, mv, mkdir, wlan) under opMu
// and collects raw 0x83..0x85 response frames for the requesting relay client.
func (m *Manager) RelayLoadCommand(rawFrame []byte, timeout time.Duration) ([][]byte, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if err := m.checkNotHeld(); err != nil {
		return nil, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if err := m.checkNotHeld(); err != nil {
		return nil, err
	}

	if _, err := m.tr.Write(rawFrame); err != nil {
		return nil, err
	}
	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 8192)
	deadline := time.Now().Add(timeout)
	var out [][]byte
	for time.Now().Before(deadline) {
		_ = m.tr.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := m.tr.Read(buf)
		if n > 0 {
			for _, f := range dec.Feed(buf[:n]) {
				raw := protocol.BuildFrame(f.Type, f.Payload)
				switch f.Type {
				case protocol.PTypeLoadInfo:
					out = append(out, raw)
				case protocol.PTypeLoadFinish, protocol.PTypeLoadError:
					out = append(out, raw)
					return out, nil
				case protocol.PTypeNormalInfo:
					m.broadcastNormalInfo(raw)
					if strings.Contains(string(f.Payload), "Machine is in Hold") {
						return out, ErrMachineInHold
					}
				case protocol.PTypeStatusRes:
					m.mu.Lock()
					m.statusRawFrame = raw
					m.mu.Unlock()
				case protocol.PTypeDiagRes:
					m.mu.Lock()
					m.diagRawFrame = raw
					m.mu.Unlock()
				}
			}
		}
		if err != nil {
			if isTimeoutErr(err) {
				continue
			}
			return out, err
		}
	}
	return out, errors.New("timed out waiting for load finish frame")
}

// RelayConfigStreamCommand forwards `config-get-all` under opMu and collects all
// PTYPE_NORMAL_INFO (0x90) frames until EOT (0x04 — either framed or raw unframed byte)
// or a short idle tail after receiving config lines.
func (m *Manager) RelayConfigStreamCommand(rawFrame []byte, timeout time.Duration) ([][]byte, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if err := m.checkNotHeld(); err != nil {
		return nil, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if err := m.checkNotHeld(); err != nil {
		return nil, err
	}
	if _, err := m.tr.Write(rawFrame); err != nil {
		return nil, err
	}
	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 8192)
	hardDeadline := time.Now().Add(timeout)
	idleDeadline := hardDeadline
	sawLines := false
	var out [][]byte
	for time.Now().Before(idleDeadline) {
		step := 200 * time.Millisecond
		if sawLines {
			step = 120 * time.Millisecond
		}
		readDL := time.Now().Add(step)
		if readDL.After(idleDeadline) {
			readDL = idleDeadline
		}
		_ = m.tr.SetReadDeadline(readDL)
		n, err := m.tr.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			frames := dec.Feed(chunk)
			for _, f := range frames {
				raw := protocol.BuildFrame(f.Type, f.Payload)
				switch f.Type {
				case protocol.PTypeNormalInfo:
					sawLines = true
					out = append(out, raw)
					// Extend sliding idle window on every received frame, capped at hardDeadline.
					tail := time.Now().Add(200 * time.Millisecond)
					if tail.After(hardDeadline) {
						tail = hardDeadline
					}
					idleDeadline = tail
					for _, b := range f.Payload {
						if b == 0x04 {
							return out, nil
						}
					}
				case protocol.PTypeStatusRes:
					m.mu.Lock()
					m.statusRawFrame = raw
					m.mu.Unlock()
				case protocol.PTypeDiagRes:
					m.mu.Lock()
					m.diagRawFrame = raw
					m.mu.Unlock()
				}
			}
			// Real firmware emits the terminating EOT (0x04) as a raw unframed byte via _putc(EOT).
			if sawLines && !dec.InFrame() && chunk[len(chunk)-1] == 0x04 {
				return out, nil
			}
		}
		if err != nil {
			if isTimeoutErr(err) {
				if sawLines && !time.Now().Before(idleDeadline) {
					return out, nil
				}
				continue
			}
			return out, err
		}
	}
	return out, nil
}

// RelayMultiCommand forwards a raw PTYPE_CTRL_MULTI frame under opMu and broadcasts
// any 0x90 responses received to all subscribed relay clients, shrinking the tail
// window promptly once output arrives so interactive commands stay fast.
func (m *Manager) RelayMultiCommand(rawFrame []byte, wait time.Duration) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := m.checkWritable(); err != nil {
		return err
	}

	if _, err := m.tr.Write(rawFrame); err != nil {
		return err
	}
	wasPeripheralToggle := false
	cmdDec := protocol.NewFrameDecoder()
	for _, cf := range cmdDec.Feed(rawFrame) {
		if cf.Type == protocol.PTypeCtrlMulti && isPeripheralToggleCmd(strings.TrimSpace(string(cf.Payload))) {
			wasPeripheralToggle = true
			break
		}
	}
	dec := protocol.NewFrameDecoder()
	buf := make([]byte, 4096)
	hardDeadline := time.Now().Add(wait)
	idleDeadline := hardDeadline
	sawReply := false
	for time.Now().Before(idleDeadline) {
		step := 80 * time.Millisecond
		if sawReply {
			step = 35 * time.Millisecond
		}
		readDL := time.Now().Add(step)
		if readDL.After(idleDeadline) {
			readDL = idleDeadline
		}
		_ = m.tr.SetReadDeadline(readDL)
		n, err := m.tr.Read(buf)
		if n > 0 {
			for _, f := range dec.Feed(buf[:n]) {
				raw := protocol.BuildFrame(f.Type, f.Payload)
				switch f.Type {
				case protocol.PTypeNormalInfo:
					sawReply = true
					m.broadcastNormalInfo(raw)
					// Extend sliding idle window on every received frame, capped at hardDeadline.
					tail := time.Now().Add(45 * time.Millisecond)
					if tail.After(hardDeadline) {
						tail = hardDeadline
					}
					idleDeadline = tail
				case protocol.PTypeStatusRes:
					m.mu.Lock()
					m.statusRawFrame = raw
					m.mu.Unlock()
				case protocol.PTypeDiagRes:
					m.mu.Lock()
					m.diagRawFrame = raw
					m.mu.Unlock()
				}
			}
		}
		if err != nil {
			if isTimeoutErr(err) {
				if sawReply && !time.Now().Before(idleDeadline) {
					break
				}
				continue
			}
			return err
		}
	}
	if wasPeripheralToggle {
		m.pollDiagnoseLocked()
	}
	return nil
}

// TryAcquireForTransfer reserves opMu and OwnerTransfer exclusively for a stateful binary
// session initiated by a multiplexed relay client. It rejects immediately if disconnected
// or owned by another relay/transfer, and retries briefly (up to 300ms) only when opMu is
// temporarily held by a routine background poll.
func (m *Manager) TryAcquireForTransfer() (transport.Transport, func(), error) {
	if err := m.checkNotHeld(); err != nil {
		return nil, nil, err
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		m.mu.Lock()
		if !m.connected {
			m.mu.Unlock()
			return nil, nil, ErrNotConn
		}
		if m.owner == OwnerRelay {
			m.mu.Unlock()
			return nil, nil, ErrBusyRelay
		}
		if m.owner == OwnerTransfer {
			m.mu.Unlock()
			return nil, nil, ErrBusyXfer
		}
		m.mu.Unlock()

		if m.opMu.TryLock() {
			m.mu.Lock()
			if !m.connected {
				m.mu.Unlock()
				m.opMu.Unlock()
				return nil, nil, ErrNotConn
			}
			if m.owner == OwnerRelay {
				m.mu.Unlock()
				m.opMu.Unlock()
				return nil, nil, ErrBusyRelay
			}
			if m.owner == OwnerTransfer {
				m.mu.Unlock()
				m.opMu.Unlock()
				return nil, nil, ErrBusyXfer
			}
			if m.status != nil && strings.EqualFold(m.status.State, "Hold") {
				m.mu.Unlock()
				m.opMu.Unlock()
				return nil, nil, ErrMachineInHold
			}
			m.owner = OwnerTransfer
			m.mu.Unlock()
			break
		}
		if time.Now().After(deadline) {
			return nil, nil, ErrBusyXfer
		}
		time.Sleep(10 * time.Millisecond)
	}

	released := false
	release := func() {
		m.mu.Lock()
		if released {
			m.mu.Unlock()
			return
		}
		released = true
		m.mu.Unlock()
		// Drain stale bytes BEFORE exposing OwnerBridge so SendRealtime / Snapshot
		// never race against drainAndResetLocked().
		m.drainAndResetLocked()
		m.mu.Lock()
		if m.owner == OwnerTransfer {
			m.owner = OwnerBridge
		}
		m.mu.Unlock()
		m.opMu.Unlock()
	}
	return m.tr, release, nil
}
