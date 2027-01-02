package machine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/transport"
	"github.com/slaesh/carvera-bridge/internal/xmodem"
)

type Owner string

const (
	OwnerBridge   Owner = "bridge"
	OwnerRelay    Owner = "relay"
	OwnerTransfer Owner = "transfer"
)

var (
	ErrBusyRelay     = errors.New("transport owned by controller relay")
	ErrBusyXfer      = errors.New("transport busy with file transfer")
	ErrNotConn       = errors.New("machine not connected")
	ErrMachineInHold = errors.New("machine is in Hold (paused); resume (~) or abort (0x18) first")
)

type FileEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	IsDir    bool   `json:"isDir"`
	Size     int64  `json:"size"`
	Modified string `json:"modified,omitempty"`
}

type Snapshot struct {
	Connected       bool
	Protocol        protocol.WireProtocol
	Owner           Owner
	FirmwareVersion string
	Status          *protocol.MachineStatus
	UpdatedAt       time.Time
}

const (
	// Close and reopen the transport after this many missed polls when status is stale.
	maxConsecutivePollMisses = 5
	staleStatusThreshold     = 15 * time.Second
)

// Manager coordinates exclusive access to one Carvera transport across REST, polling, and relay.
type Manager struct {
	tr         transport.Transport
	safeMode   bool
	targetBaud int
	settings   *SettingsStore
	logs       *LogRing

	mu                    sync.Mutex
	opMu                  sync.Mutex // serializes normal commands/polls/transfers (bypassed by E-Stop!)
	session               *protocol.Session
	relaySession          *protocol.Session // passive read-only decoder used during relay sessions
	connected             bool
	owner                 Owner
	fwVer                 string
	cachedAnchors         *AnchorsInfo
	status                *protocol.MachineStatus
	statusRawFrame        []byte
	parserState           *protocol.ParserState
	diagnoseState         *protocol.DiagnoseState
	diagRawFrame          []byte
	featureOverrides      map[string]FeatureOverride
	multiplexRelayEnabled bool
	normalInfoSubs        map[chan []byte]struct{}
	idlePollCounter       int
	consecutivePollMisses int
	updatedAt             time.Time
	onStatus              func(Snapshot)
}

func NewManager(tr transport.Transport, safeMode bool) *Manager {
	defs := DefaultRuntimeSettings()
	logs := NewLogRing(500, defs.LogLevel)
	st := NewSettingsStore(defs, "")
	st.OnChange(func(next RuntimeSettings) {
		logs.SetLevel(next.LogLevel)
	})
	return &Manager{
		tr:           tr,
		safeMode:     safeMode,
		settings:     st,
		logs:         logs,
		session:        protocol.NewSession(protocol.ProtoMakera),
		relaySession:   protocol.NewSession(protocol.ProtoMakera),
		owner:          OwnerBridge,
		normalInfoSubs: make(map[chan []byte]struct{}),
	}
}

func (m *Manager) SetSettingsStore(store *SettingsStore) {
	if store == nil {
		return
	}
	m.mu.Lock()
	m.settings = store
	m.logs.SetLevel(store.Get().LogLevel)
	m.mu.Unlock()
	store.OnChange(func(next RuntimeSettings) {
		m.logs.SetLevel(next.LogLevel)
	})
}

func (m *Manager) Settings() RuntimeSettings {
	m.mu.Lock()
	st := m.settings
	m.mu.Unlock()
	return st.Get()
}

func (m *Manager) UpdateSettings(patch RuntimeSettingsPatch) (RuntimeSettings, error) {
	m.mu.Lock()
	st := m.settings
	m.mu.Unlock()
	next, err := st.ApplyPatch(patch)
	if err == nil {
		m.Logf("info", "settings updated: run=%dms idle=%dms alarm=%dms flush=%v(%d) $G=%v(every %d) log=%s",
			next.PollRunMs, next.PollIdleMs, next.PollAlarmMs,
			next.ConnectFlushEnabled, next.ConnectFlushCount,
			next.ParserStatePollEnabled, next.ParserStatePollEveryN, next.LogLevel)
	}
	return next, err
}

func (m *Manager) Logs(limit int) (string, []string) {
	return m.logs.Level(), m.logs.Recent(limit)
}

func (m *Manager) Logf(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	m.logs.Add(level, msg)
	if levelRank(level) >= levelRank(m.logs.Level()) {
		log.Printf("[%s] %s", level, msg)
	}
}

// NextPollInterval returns the adaptive status poll delay for the current machine state.
func (m *Manager) NextPollInterval() time.Duration {
	snap := m.Snapshot()
	state := "Idle"
	if !snap.Connected {
		state = "Offline"
	} else if snap.Status != nil && snap.Status.State != "" {
		state = snap.Status.State
	}
	return m.Settings().PollIntervalForState(state)
}

// SetTargetBaud configures an optional runtime baud-rate upgrade target for USB serial
// connections running Carvera Community Firmware (>= v2.1.0). Set to 0 to disable.
func (m *Manager) SetTargetBaud(baud int) {
	m.mu.Lock()
	m.targetBaud = baud
	m.mu.Unlock()
}

// CurrentBaud returns the active serial baud rate, or 0 for non-serial transports.
func (m *Manager) CurrentBaud() int {
	if bs, ok := m.tr.(transport.BaudSwitcher); ok {
		return bs.Baud()
	}
	return 0
}

func (m *Manager) OnStatus(fn func(Snapshot)) {
	m.mu.Lock()
	m.onStatus = fn
	m.mu.Unlock()
}

func (m *Manager) TransportAddress() string { return m.tr.Address() }

func (m *Manager) Connect(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.connectLocked(ctx, false)
}

func (m *Manager) connectLocked(ctx context.Context, preserveOwner bool) error {
	if !preserveOwner {
		m.mu.Lock()
		owner := m.owner
		m.mu.Unlock()
		if owner == OwnerRelay {
			return ErrBusyRelay
		}
		if owner == OwnerTransfer {
			return ErrBusyXfer
		}
	}
	if err := m.tr.Open(ctx); err != nil {
		m.mu.Lock()
		m.connected = false
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	if !preserveOwner {
		if m.owner == OwnerRelay {
			m.mu.Unlock()
			return ErrBusyRelay
		}
		if m.owner == OwnerTransfer {
			m.mu.Unlock()
			return ErrBusyXfer
		}
		m.owner = OwnerBridge
	}
	m.connected = true
	m.consecutivePollMisses = 0
	m.session.ResetParser()
	cfg := m.settings.Get()
	m.mu.Unlock()

	if cfg.ConnectFlushEnabled {
		m.flushOnConnectLocked(cfg.ConnectFlushCount)
	}

	if lines, err := m.execCommandLocked("version", 1200*time.Millisecond); err == nil {
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(trimmed), "version =") {
				m.mu.Lock()
				m.fwVer = strings.TrimSpace(trimmed[len("version ="):])
				m.mu.Unlock()
				break
			}
		}
	}
	m.pollDiagnoseLocked()

	if feats := m.Features(); len(feats) > 0 {
		m.Logf("info", "features: baud_upgrade=%t(%s) ls_hidden=%t(%s) hold_reject=%t(%s) ctrl_priority=%t(%s) wp_uart2_baud=%t(%s) multiplex_relay=%t(%s)",
			feats[FeatureBaudUpgrade].Enabled, feats[FeatureBaudUpgrade].Source,
			feats[FeatureLsHidden].Enabled, feats[FeatureLsHidden].Source,
			feats[FeatureHoldReject].Enabled, feats[FeatureHoldReject].Source,
			feats[FeatureCtrlPriority].Enabled, feats[FeatureCtrlPriority].Source,
			feats[FeatureWPUart2Baud].Enabled, feats[FeatureWPUart2Baud].Source,
			feats[FeatureMultiplexRelay].Enabled, feats[FeatureMultiplexRelay].Source,
		)
	}

	m.mu.Lock()
	targetBaud := m.targetBaud
	m.mu.Unlock()
	if targetBaud > 0 && !m.isFeatureExplicitlyDisabled(FeatureBaudUpgrade) {
		oldBaud := m.CurrentBaud()
		if err := m.negotiateBaudLocked(targetBaud); err != nil {
			log.Printf("serial baud upgrade to %d skipped (%v); staying at %d", targetBaud, err, m.CurrentBaud())
		} else if bs, ok := m.tr.(transport.BaudSwitcher); ok && bs.Baud() != oldBaud {
			log.Printf("serial baud upgraded to %d", bs.Baud())
		}
	}
	return nil
}

// negotiateBaudLocked upgrades a USB serial link via the Community Firmware `baud <rate>`
// shell command, verifies communication with `?`, and reverts to the previous baud on failure.
//
// Note: SimpleShell::baud_command calls set_baud_temporary() immediately after printf("ok\n"),
// which can switch the UART baud register while "ok\n" is still in the TX FIFO and corrupt that
// frame. Like Carvera_Controller, we therefore only abort early on an explicit error response
// and otherwise switch to target baud and verify with `?`.
func (m *Manager) negotiateBaudLocked(target int) error {
	bs, ok := m.tr.(transport.BaudSwitcher)
	if !ok {
		return nil
	}
	oldBaud := bs.Baud()
	if oldBaud == target || target <= 0 {
		return nil
	}
	if !bs.SupportsBaud(target) {
		return fmt.Errorf("unsupported host serial baud rate: %d", target)
	}

	if _, err := m.tr.Write(m.session.EncodeCommand(fmt.Sprintf("baud %d", target))); err != nil {
		return fmt.Errorf("send baud command: %w", err)
	}

	// Brief window to catch explicit rejections (Stock firmware / Makera Z1) and let TX settle.
	msgs := m.readMessages(150 * time.Millisecond)
	for _, msg := range msgs {
		if msg.Kind != protocol.MessageLine {
			continue
		}
		l := strings.ToLower(strings.TrimSpace(msg.Text))
		if strings.Contains(l, "error") || strings.Contains(l, "unknown") {
			return fmt.Errorf("firmware rejected baud command: %s", strings.TrimSpace(msg.Text))
		}
	}

	if err := bs.SetBaud(target); err != nil {
		return fmt.Errorf("host set baud %d: %w", target, err)
	}
	m.session.ResetParser()

	if m.verifyStatusAtCurrentBaudLocked() {
		return nil
	}

	// Best-effort revert: machine may still be at target baud.
	_, _ = m.tr.Write(m.session.EncodeCommand(fmt.Sprintf("baud %d", oldBaud)))
	time.Sleep(150 * time.Millisecond)
	_ = bs.SetBaud(oldBaud)
	m.session.ResetParser()
	return fmt.Errorf("no status response at %d baud", target)
}

func (m *Manager) verifyStatusAtCurrentBaudLocked() bool {
	if _, err := m.tr.Write(m.session.EncodeRealtime('?')); err != nil {
		return false
	}
	msgs := m.readMessages(1500 * time.Millisecond)
	for _, msg := range msgs {
		if msg.Kind == protocol.MessageLine && strings.Contains(msg.Text, "<") && strings.Contains(msg.Text, ">") {
			if st, err := protocol.ParseStatusLine(msg.Text); err == nil {
				m.mu.Lock()
				m.status = &st
				m.statusRawFrame = protocol.BuildFrame(protocol.PTypeStatusRes, []byte(msg.Text+"\r\n"))
				m.updatedAt = time.Now().UTC()
				m.mu.Unlock()
				return true
			}
		}
	}
	return false
}

func (m *Manager) Close() error {
	m.mu.Lock()
	m.connected = false
	m.statusRawFrame = nil
	m.diagRawFrame = nil
	m.mu.Unlock()
	return m.tr.Close()
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	var stCopy *protocol.MachineStatus
	if m.status != nil {
		cp := *m.status
		stCopy = &cp
	}
	return Snapshot{
		Connected:       m.connected,
		Protocol:        m.session.Name(),
		Owner:           m.owner,
		FirmwareVersion: m.fwVer,
		Status:          stCopy,
		UpdatedAt:       m.updatedAt,
	}
}

func (m *Manager) checkWritable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.connected {
		return ErrNotConn
	}
	if m.owner == OwnerRelay {
		return ErrBusyRelay
	}
	if m.owner == OwnerTransfer {
		return ErrBusyXfer
	}
	return nil
}

func (m *Manager) isHeld() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status != nil && strings.EqualFold(m.status.State, "Hold")
}

func (m *Manager) checkNotHeld() error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	if m.isHeld() {
		return ErrMachineInHold
	}
	return nil
}

func isAllowedDuringHoldMDI(cmd string) bool {
	upper := strings.ToUpper(strings.TrimSpace(cmd))
	return upper == "DIAGNOSE" || upper == "M999" || upper == "$X"
}

// flushOnConnectLocked clears stale error/buffer bytes after connect (inspired by carve-control c028487).
func (m *Manager) flushOnConnectLocked(count int) {
	count = clampInt(count, 1, 5)
	_, _ = m.tr.Write(m.session.EncodeCommand(""))
	for i := 0; i < count; i++ {
		_, _ = m.tr.Write(m.session.EncodeCommand("echo"))
	}
	_ = m.readMessages(180 * time.Millisecond)
	m.session.ResetParser()
	m.Logf("debug", "connect flush completed (%d echo)", count)
}

// PollStatus sends `?` and updates the cached MachineStatus.
// When idle, it periodically sends `$G` according to runtime settings to refresh ParserState.
func (m *Manager) PollStatus() error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	if !m.opMu.TryLock() {
		return nil
	}
	defer m.opMu.Unlock()

	if _, err := m.tr.Write(m.session.EncodeRealtime('?')); err != nil {
		m.mu.Lock()
		m.connected = false
		m.statusRawFrame = nil
		m.diagRawFrame = nil
		m.consecutivePollMisses = 0
		cb := m.onStatus
		m.mu.Unlock()
		_ = m.tr.Close()
		m.Logf("warn", "status poll write failed (%v); closing transport for auto-reconnect", err)
		if cb != nil {
			cb(m.Snapshot())
		}
		return err
	}
	msgs := m.readMessages(500 * time.Millisecond)
	var polledState string
	sawStatus := false
	for _, msg := range msgs {
		if msg.Kind == protocol.MessageLine {
			if strings.Contains(msg.Text, "<") && strings.Contains(msg.Text, ">") {
				if st, err := protocol.ParseStatusLine(msg.Text); err == nil {
					sawStatus = true
					m.mu.Lock()
					if m.parserState != nil {
						ps := *m.parserState
						st.ParserState = &ps
					}
					if m.diagnoseState != nil {
						ds := *m.diagnoseState
						st.Diagnose = &ds
					}
					m.status = &st
					m.statusRawFrame = protocol.BuildFrame(protocol.PTypeStatusRes, []byte(msg.Text+"\r\n"))
					m.updatedAt = time.Now().UTC()
					m.consecutivePollMisses = 0
					polledState = st.State
					cb := m.onStatus
					m.mu.Unlock()
					if cb != nil {
						cb(m.Snapshot())
					}
				}
			} else if strings.TrimSpace(msg.Text) != "" {
				m.broadcastNormalInfo(protocol.BuildFrame(protocol.PTypeNormalInfo, []byte(msg.Text+"\r\n")))
			}
		}
	}

	if !sawStatus {
		m.mu.Lock()
		m.consecutivePollMisses++
		misses := m.consecutivePollMisses
		lastUpd := m.updatedAt
		isOwnerBridge := m.owner == OwnerBridge
		m.mu.Unlock()
		stale := lastUpd.IsZero() || time.Since(lastUpd) >= staleStatusThreshold
		if isOwnerBridge && misses >= maxConsecutivePollMisses && stale {
			m.mu.Lock()
			m.connected = false
			m.statusRawFrame = nil
			m.diagRawFrame = nil
			m.consecutivePollMisses = 0
			cb := m.onStatus
			m.mu.Unlock()
			_ = m.tr.Close()
			if lastUpd.IsZero() {
				m.Logf("warn", "status poll timed out %dx (no status received yet); closing transport for auto-reconnect", misses)
			} else {
				m.Logf("warn", "status poll timed out %dx (last status %s ago); closing transport for auto-reconnect", misses, time.Since(lastUpd).Round(time.Second))
			}
			if cb != nil {
				cb(m.Snapshot())
			}
			return ErrNotConn
		}
	}

	// Optional $G modal parser state poll (only while Idle so cutting throughput is never impacted)
	if polledState == "Idle" {
		cfg := m.Settings()
		if cfg.ParserStatePollEnabled {
			m.mu.Lock()
			m.idlePollCounter++
			shouldPollG := m.idlePollCounter >= cfg.ParserStatePollEveryN
			if shouldPollG {
				m.idlePollCounter = 0
			}
			m.mu.Unlock()
			if shouldPollG {
				if lines, err := m.execCommandLocked("$G", 600*time.Millisecond); err == nil {
					for _, l := range lines {
						if ps, perr := protocol.ParseParserState(l); perr == nil {
							m.mu.Lock()
							m.parserState = &ps
							if m.status != nil {
								cp := ps
								m.status.ParserState = &cp
							}
							cb := m.onStatus
							m.mu.Unlock()
							if cb != nil {
								cb(m.Snapshot())
							}
							break
						}
					}
				}
				m.pollDiagnoseLocked()
			}
		}
	}
	return nil
}

// SetOverride sends a typed feed/spindle/laser override percentage command to the Carvera.
func (m *Manager) SetOverride(target string, percent int) error {
	percent = clampInt(percent, 10, 200)
	var cmd string
	switch target {
	case "feed":
		cmd = fmt.Sprintf("M220 S%d", percent)
	case "spindle":
		cmd = fmt.Sprintf("M223 S%d", percent)
	case "laser":
		cmd = fmt.Sprintf("M325 S%d", percent)
	default:
		return fmt.Errorf("unsupported override target %q", target)
	}
	lines, err := m.SendMDI(cmd)
	if err != nil {
		return err
	}
	return checkFirmwareLinesError("override "+target, lines)
}

// Abort immediately writes realtime 0x18 bypassing normal polling locks.
func (m *Manager) Abort() error {
	m.mu.Lock()
	conn := m.connected
	owner := m.owner
	frame := m.session.EncodeRealtime(0x18)
	m.mu.Unlock()
	if !conn {
		return ErrNotConn
	}
	if owner == OwnerRelay {
		return ErrBusyRelay
	}
	_, err := m.tr.Write(frame)
	return err
}

func (m *Manager) SendRealtime(ch byte) error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	m.mu.Lock()
	frame := m.session.EncodeRealtime(ch)
	m.mu.Unlock()
	_, err := m.tr.Write(frame)
	return err
}

func isPeripheralToggleCmd(cmd string) bool {
	upper := strings.ToUpper(strings.TrimSpace(cmd))
	for _, code := range []string{"M821", "M822", "M7", "M9", "M801", "M802", "M811", "M812", "M331", "M332", "M321", "M322", "M323"} {
		if upper == code || strings.HasPrefix(upper, code+" ") || strings.HasPrefix(upper, code+"S") {
			return true
		}
	}
	return false
}

func (m *Manager) pollDiagnoseLocked() {
	lines, err := m.execCommandLocked("diagnose", 600*time.Millisecond)
	if err != nil {
		return
	}
	for _, l := range lines {
		if ds, derr := protocol.ParseDiagnoseReport(l); derr == nil {
			m.mu.Lock()
			m.diagnoseState = &ds
			m.diagRawFrame = protocol.BuildFrame(protocol.PTypeDiagRes, []byte(l+"\r\n"))
			if m.status != nil {
				cp := ds
				m.status.Diagnose = &cp
			}
			cb := m.onStatus
			m.mu.Unlock()
			if cb != nil {
				cb(m.Snapshot())
			}
			return
		}
	}
}

func isMotionMDICmd(cmd string) bool {
	for _, rawTok := range strings.Fields(strings.ToUpper(strings.TrimSpace(cmd))) {
		switch rawTok {
		case "G90", "G91", "G53", "G20", "G21":
			continue
		case "G0", "G00", "G1", "G01", "G2", "G02", "G3", "G03", "G28", "$H":
			return true
		}
		if strings.HasPrefix(rawTok, "G38.") || (len(rawTok) >= 2 && rawTok[0] == 'T' && rawTok[1] >= '0' && rawTok[1] <= '9') {
			return true
		}
		return false
	}
	return false
}

func (m *Manager) SendMDI(cmd string) ([]string, error) {
	if err := ValidateMDICommand(cmd, m.safeMode); err != nil {
		return nil, err
	}
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	if !isAllowedDuringHoldMDI(cmd) && m.isHeld() {
		return nil, ErrMachineInHold
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	wait := 1500 * time.Millisecond
	if isMotionMDICmd(cmd) {
		wait = 250 * time.Millisecond
	}
	lines, err := m.execCommandLocked(cmd, wait)
	if err == nil && isPeripheralToggleCmd(cmd) {
		m.pollDiagnoseLocked()
	}
	return lines, err
}

func (m *Manager) ListFiles(dir string) ([]FileEntry, string, error) {
	return m.listFilesInternal(dir, false)
}

// ListFilesAll lists directory entries including hidden dotfiles via `ls -e -a -s`.
// On firmware without `-a` support, unknown flags are ignored safely.
func (m *Manager) ListFilesAll(dir string) ([]FileEntry, string, error) {
	return m.listFilesInternal(dir, true)
}

func (m *Manager) listFilesInternal(dir string, includeHidden bool) ([]FileEntry, string, error) {
	cleanDir, err := ValidateDirPath(dir)
	if err != nil {
		return nil, "", err
	}
	if err := m.checkNotHeld(); err != nil {
		return nil, "", err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	lsCmd := "ls -e -s "
	if includeHidden && !m.isFeatureExplicitlyDisabled(FeatureLsHidden) {
		lsCmd = "ls -e -a -s "
	}
	lines, err := m.execLoadCommandLocked(lsCmd+protocol.EscapePath(cleanDir), 2500*time.Millisecond)
	if err != nil {
		return nil, cleanDir, err
	}
	var entries []FileEntry
	for _, raw := range lines {
		fields := strings.Fields(strings.TrimSpace(raw))
		if len(fields) == 0 {
			continue
		}
		name := fields[0]
		isDir := strings.HasSuffix(name, "/")
		var size int64
		if len(fields) > 1 {
			size, _ = strconv.ParseInt(fields[1], 10, 64)
		}
		mod := ""
		if len(fields) > 2 {
			mod = fields[2]
		}
		entries = append(entries, FileEntry{
			Name:     strings.TrimSuffix(name, "/"),
			Path:     path.Join(cleanDir, strings.TrimSuffix(name, "/")),
			IsDir:    isDir,
			Size:     size,
			Modified: mod,
		})
	}
	return entries, cleanDir, nil
}

func (m *Manager) UploadGcode(name string, data []byte, skipIfSame bool) (string, string, bool, int64, error) {
	return m.UploadGcodeWithProgress(name, data, skipIfSame, nil)
}

func (m *Manager) UploadGcodeWithProgress(
	name string,
	data []byte,
	skipIfSame bool,
	onProgress func(sent, total int),
) (string, string, bool, int64, error) {
	target, err := ValidateGcodePath("/sd/gcodes/" + path.Base(strings.TrimSpace(name)))
	if err != nil {
		return "", "", false, 0, err
	}
	if err := m.checkNotHeld(); err != nil {
		return target, "", false, 0, err
	}
	t0 := time.Now()
	sum := md5.Sum(data)
	localMD5 := hex.EncodeToString(sum[:])

	m.opMu.Lock()
	defer m.opMu.Unlock()

	if skipIfSame {
		if lines, err := m.execLoadCommandLocked("md5sum "+protocol.EscapePath(target)+" -e", 1500*time.Millisecond); err == nil && len(lines) > 0 {
			remoteMD5 := strings.Fields(strings.TrimSpace(lines[0]))
			if len(remoteMD5) > 0 && strings.EqualFold(remoteMD5[0], localMD5) {
				return target, localMD5, true, time.Since(t0).Milliseconds(), nil
			}
		}
	}

	m.mu.Lock()
	m.owner = OwnerTransfer
	m.mu.Unlock()
	defer func() {
		m.drainAndResetLocked()
		m.mu.Lock()
		if m.owner == OwnerTransfer {
			m.owner = OwnerBridge
		}
		m.mu.Unlock()
	}()

	if _, err := m.tr.Write(m.session.EncodeFileCommand("upload " + protocol.EscapePath(target))); err != nil {
		return target, "", false, 0, err
	}
	md5Hex, err := xmodem.SendFramed(m.tr, data, onProgress)
	if err != nil {
		return target, "", false, 0, err
	}
	return target, md5Hex, false, time.Since(t0).Milliseconds(), nil
}

func (m *Manager) DownloadFile(rawPath string) ([]byte, error) {
	data, _, err := m.DownloadFileIfModified(rawPath, "")
	return data, err
}

// DownloadFileIfModified downloads a file from /sd/ and aborts immediately after PTYPE_FILE_MD5
// if ifMatchMD5 matches the firmware-reported hash (returning xmodem.ErrNotModified).
func (m *Manager) DownloadFileIfModified(rawPath, ifMatchMD5 string) ([]byte, string, error) {
	clean, err := ValidateDownloadPath(rawPath)
	if err != nil {
		return nil, "", err
	}
	if err := m.checkNotHeld(); err != nil {
		return nil, "", err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	m.owner = OwnerTransfer
	m.mu.Unlock()
	defer func() {
		m.drainAndResetLocked()
		m.mu.Lock()
		if m.owner == OwnerTransfer {
			m.owner = OwnerBridge
		}
		m.mu.Unlock()
	}()

	if _, err := m.tr.Write(m.session.EncodeFileCommand("download " + protocol.EscapePath(clean))); err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	_, md5Hex, err := xmodem.RecvFramedIfModified(m.tr, &buf, ifMatchMD5, nil)
	if err != nil {
		// Carvera firmware transparently serves `/sd/gcodes/.lz/<file>` (QuickLZ 1.5.0 Level 3)
		// while reporting the MD5 of the uncompressed `.nc` file — decompress and re-verify MD5!
		if errors.Is(err, xmodem.ErrMD5Invalid) && buf.Len() > 0 {
			if dec, derr := xmodem.DecompressCarveraLZ(buf.Bytes()); derr == nil {
				sum := md5.Sum(dec)
				decMD5 := hex.EncodeToString(sum[:])
				if strings.Contains(err.Error(), "expected="+decMD5) {
					m.Logf("info", "decompressed Carvera .lz %s (%d -> %d bytes, md5=%s)", clean, buf.Len(), len(dec), decMD5)
					return dec, decMD5, nil
				}
			}
		}
		return nil, md5Hex, err
	}
	return buf.Bytes(), md5Hex, nil
}

func checkFirmwareLinesError(action string, lines []string) error {
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		lower := strings.ToLower(l)
		if strings.HasPrefix(lower, "error") ||
			strings.Contains(lower, "unknown command") ||
			strings.Contains(lower, "not found") ||
			strings.Contains(lower, "no such file") ||
			strings.Contains(lower, "cannot ") ||
			strings.Contains(lower, "could not ") ||
			strings.Contains(lower, "failed") ||
			strings.Contains(lower, "already playing") {
			return fmt.Errorf("%s failed: %s", action, l)
		}
	}
	return nil
}

func (m *Manager) DeleteGcode(rawPath string) error {
	return m.DeleteGcodeRecursive(rawPath, false)
}

func (m *Manager) DeleteGcodeRecursive(rawPath string, recursive bool) error {
	trimmed := strings.TrimRight(strings.TrimSpace(rawPath), "/")
	clean, err := ValidateGcodePath(trimmed)
	if err != nil {
		return err
	}
	if clean == "/sd/gcodes" {
		return fmt.Errorf("%w: refusing to delete /sd/gcodes root", ErrForbiddenPath)
	}
	if err := m.checkNotHeld(); err != nil {
		return err
	}
	if recursive {
		return m.deleteDirRecursive(clean, 0)
	}
	return m.removeSinglePath(clean)
}

func (m *Manager) removeSinglePath(clean string) error {
	cmd := "rm " + protocol.EscapePath(clean) + " -e"
	m.opMu.Lock()
	defer m.opMu.Unlock()
	lines, err := m.execCommandLocked(cmd, 1500*time.Millisecond)
	log.Printf("delete %q -> err=%v lines=%q", clean, err, lines)
	if err != nil {
		return err
	}
	return checkFirmwareLinesError("delete", lines)
}

func (m *Manager) deleteDirRecursive(clean string, depth int) error {
	if depth > 10 {
		return fmt.Errorf("delete failed: max directory depth exceeded at %s", clean)
	}
	entries, _, err := m.ListFilesAll(clean)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		child := strings.TrimRight(entry.Path, "/")
		if _, err := ValidateGcodePath(child); err != nil {
			return err
		}
		if entry.IsDir {
			if err := m.deleteDirRecursive(child, depth+1); err != nil {
				return err
			}
		} else {
			if err := m.removeSinglePath(child); err != nil {
				return err
			}
		}
	}
	if err := m.removeSinglePath(clean); err != nil {
		// Carvera firmware `ls` skips dotfiles (p->d_name[0] == '.'), so factory folders
		// packaged on macOS can retain `.DS_Store` even after `ls` reports the folder empty.
		_ = m.removeSinglePath(clean + "/.DS_Store")
		if retryErr := m.removeSinglePath(clean); retryErr != nil {
			return fmt.Errorf("%w (folder may contain hidden dotfiles such as ._*, which Carvera firmware omits from ls output)", retryErr)
		}
	}
	return nil
}

// AnchorPoint holds a 2D machine coordinate in millimeters.
type AnchorPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// AnchorPoint3D holds a 3D machine coordinate/offset in millimeters.
type AnchorPoint3D struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

// AnchorsInfo contains the firmware-calibrated anchor coordinates and laser offset (read-only).
type AnchorsInfo struct {
	Anchor1       AnchorPoint   `json:"anchor1"`
	Anchor2       AnchorPoint   `json:"anchor2"`
	Anchor2Offset AnchorPoint   `json:"anchor2Offset"`
	LaserOffset   AnchorPoint3D `json:"laserOffset"`
}

// parseConfigFloat extracts the numeric value from a Smoothieware `config-get` reply:
// `cached: coordinate.anchor1_x is set to -360.158`
func parseConfigFloat(lines []string) (float64, bool) {
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		idx := strings.Index(line, "is set to ")
		if idx < 0 {
			continue
		}
		valStr := strings.TrimSpace(line[idx+len("is set to "):])
		if f, err := strconv.ParseFloat(valStr, 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// GetAnchors reads the effective anchor coordinates and laser offset from Smoothieware's
// config cache (read-only, never modifies machine state). Successfully read values are
// cached in memory so GET /api/v1/anchors keeps working while a job is running.
func (m *Manager) GetAnchors() (AnchorsInfo, error) {
	m.mu.Lock()
	if m.cachedAnchors != nil {
		cp := *m.cachedAnchors
		m.mu.Unlock()
		return cp, nil
	}
	m.mu.Unlock()

	if err := m.checkWritable(); err != nil {
		return AnchorsInfo{}, err
	}
	readKey := func(key string) (float64, bool, error) {
		m.opMu.Lock()
		defer m.opMu.Unlock()
		lines, err := m.execCommandLocked("config-get "+key, 1500*time.Millisecond)
		if err != nil {
			return 0, false, err
		}
		v, ok := parseConfigFloat(lines)
		return v, ok, nil
	}

	a1x, ok1x, err := readKey("coordinate.anchor1_x")
	if err != nil {
		return AnchorsInfo{}, err
	}
	a1y, ok1y, err := readKey("coordinate.anchor1_y")
	if err != nil {
		return AnchorsInfo{}, err
	}
	if !ok1x || !ok1y {
		return AnchorsInfo{}, fmt.Errorf("anchor1 coordinates not found in firmware config")
	}

	offX := 90.0
	if v, ok, err := readKey("coordinate.anchor2_offset_x"); err == nil && ok {
		offX = v
	}
	offY := 45.0
	if v, ok, err := readKey("coordinate.anchor2_offset_y"); err == nil && ok {
		offY = v
	}
	// Defaults match Carvera config.default (laser_module_offset_x/y/z)
	lOff := AnchorPoint3D{X: -37.3, Y: 4.8, Z: -45.0}
	if v, ok, err := readKey("laser_module_offset_x"); err == nil && ok {
		lOff.X = v
	}
	if v, ok, err := readKey("laser_module_offset_y"); err == nil && ok {
		lOff.Y = v
	}
	if v, ok, err := readKey("laser_module_offset_z"); err == nil && ok {
		lOff.Z = v
	}

	info := AnchorsInfo{
		Anchor1:       AnchorPoint{X: a1x, Y: a1y},
		Anchor2Offset: AnchorPoint{X: offX, Y: offY},
		Anchor2:       AnchorPoint{X: a1x + offX, Y: a1y + offY},
		LaserOffset:   lOff,
	}
	m.mu.Lock()
	m.cachedAnchors = &info
	m.mu.Unlock()
	return info, nil
}

// MakeDir creates a subdirectory strictly under /sd/gcodes/ using Smoothieware's `mkdir`.
func (m *Manager) MakeDir(rawPath string) error {
	clean, err := ValidateGcodePath(rawPath)
	if err != nil {
		return err
	}
	if err := m.checkNotHeld(); err != nil {
		return err
	}
	cmd := "mkdir " + protocol.EscapePath(clean)
	m.opMu.Lock()
	defer m.opMu.Unlock()
	lines, err := m.execCommandLocked(cmd, 1500*time.Millisecond)
	log.Printf("mkdir %q -> err=%v lines=%q", clean, err, lines)
	if err != nil {
		return err
	}
	return checkFirmwareLinesError("mkdir", lines)
}

func (m *Manager) PlayJob(rawPath string, ocodes bool) error {
	clean, err := ValidateGcodePath(rawPath)
	if err != nil {
		return err
	}
	if err := m.checkNotHeld(); err != nil {
		return err
	}
	cmd := "play " + protocol.EscapePath(clean)
	if ocodes {
		cmd += " -O"
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	lines, err := m.execCommandLocked(cmd, 1500*time.Millisecond)
	log.Printf("play %q (ocodes=%v) -> err=%v lines=%q", clean, ocodes, err, lines)
	if err != nil {
		return err
	}
	return checkFirmwareLinesError("play", lines)
}

// CreateBackupZip downloads version, /sd listing, and key config/firmware files as a read-only ZIP.
func (m *Manager) CreateBackupZip() ([]byte, error) {
	return m.CreateBackupZipWithProgress(nil)
}

// CreateBackupZipWithProgress downloads key read-only files from /sd and reports per-file progress.
func (m *Manager) CreateBackupZipWithProgress(onProgress func(file string, done, total int)) ([]byte, error) {
	if onProgress != nil {
		onProgress("sd_listing.txt", 0, 1)
	}
	entries, _, err := m.ListFiles("/sd")
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	var listing strings.Builder
	for _, e := range entries {
		present[e.Name] = true
		fmt.Fprintf(&listing, "%s %d %s\n", e.Name, e.Size, e.Modified)
	}

	candidates := []string{"config.txt", "config.default", "config-override", "cartesian.grid", "FIRMWARE.CUR", "firmware.bin"}
	targets := make([]string, 0, len(candidates))
	for _, fname := range candidates {
		if present[fname] {
			targets = append(targets, fname)
		}
	}
	total := len(targets)
	if onProgress != nil {
		onProgress("version.txt", 0, total)
	}

	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	var sums []string

	addEntry := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		h := sha256.Sum256(data)
		sums = append(sums, fmt.Sprintf("%s  %s", hex.EncodeToString(h[:]), name))
		return nil
	}

	if err := addEntry("version.txt", []byte(m.Snapshot().FirmwareVersion+"\n")); err != nil {
		return nil, err
	}
	if err := addEntry("sd_listing.txt", []byte(listing.String())); err != nil {
		return nil, err
	}
	for i, fname := range targets {
		if onProgress != nil {
			onProgress(fname, i, total)
		}
		data, err := m.DownloadFile("/sd/" + fname)
		if err != nil {
			log.Printf("backup download /sd/%s failed: %v", fname, err)
			time.Sleep(1200 * time.Millisecond)
			continue
		}
		log.Printf("backup downloaded /sd/%s (%d bytes)", fname, len(data))
		if err := addEntry(fname, data); err != nil {
			return nil, err
		}
		if onProgress != nil {
			onProgress(fname, i+1, total)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if err := addEntry("SHA256SUMS", []byte(strings.Join(sums, "\n")+"\n")); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ObserveRelayBytes passively decodes bytes sent from the Carvera to a TCP :2222
// relay client so SSE /api/v1/events keeps pushing live telemetry while the controller owns the port.
func (m *Manager) ObserveRelayBytes(data []byte) {
	m.mu.Lock()
	if m.relaySession == nil {
		m.relaySession = protocol.NewSession(m.session.Name())
	}
	msgs := m.relaySession.Feed(data, true)
	m.mu.Unlock()

	for _, msg := range msgs {
		if msg.Kind == protocol.MessageLine && strings.Contains(msg.Text, "<") && strings.Contains(msg.Text, ">") {
			if st, err := protocol.ParseStatusLine(msg.Text); err == nil {
				m.mu.Lock()
				m.status = &st
				m.statusRawFrame = protocol.BuildFrame(protocol.PTypeStatusRes, []byte(msg.Text+"\r\n"))
				m.updatedAt = time.Now().UTC()
				cb := m.onStatus
				m.mu.Unlock()
				if cb != nil {
					cb(m.Snapshot())
				}
			}
		}
	}
}

// AcquireForRelay grants exclusive transport access to a TCP :2222 controller client.
// It acquires opMu so any in-flight poll or transfer completes before the relay starts reading.
func (m *Manager) AcquireForRelay() (transport.Transport, func(), error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.connected {
		return nil, nil, ErrNotConn
	}
	if m.owner != OwnerBridge {
		return nil, nil, ErrBusyRelay
	}
	m.owner = OwnerRelay
	m.relaySession = protocol.NewSession(m.session.Name())
	release := func() {
		m.mu.Lock()
		if m.owner == OwnerRelay {
			m.owner = OwnerBridge
			m.session.ResetParser()
		}
		m.mu.Unlock()
	}
	return m.tr, release, nil
}

func (m *Manager) execCommandLocked(cmd string, wait time.Duration) ([]string, error) {
	if _, err := m.tr.Write(m.session.EncodeCommand(cmd)); err != nil {
		return nil, err
	}
	msgs := m.readMessages(wait)
	var lines []string
	for _, msg := range msgs {
		if msg.Kind == protocol.MessageLine && msg.Text != "" {
			lines = append(lines, msg.Text)
		}
	}
	return lines, nil
}

// drainAndResetLocked clears any trailing XMODEM/frame bytes left on the wire after a transfer
// and resets the protocol parser so subsequent `ls` / `md5sum` / `?` commands never stall.
func (m *Manager) drainAndResetLocked() {
	buf := make([]byte, 4096)
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		_ = m.tr.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		n, err := m.tr.Read(buf)
		if n == 0 || err != nil {
			break
		}
	}
	m.session.ResetParser()
}

func (m *Manager) execLoadCommandLocked(cmd string, wait time.Duration) ([]string, error) {
	lines, totalBytes, chunks, sawEOF, sawErr, err := m.runLoadOnceLocked(cmd, wait)
	if err == nil {
		return lines, nil
	}
	// Auto-recovery: if the firmware returned zero bytes (e.g. stale parser state right after XMODEM),
	// flush with echo + reset decoder and retry once transparently (never while paused in Hold).
	if totalBytes == 0 && chunks == 0 && !sawEOF && !sawErr && !m.isHeld() {
		m.Logf("warn", "load %q returned 0 bytes; running echo-flush auto-recovery and retrying once", cmd)
		m.flushOnConnectLocked(2)
		lines, _, _, _, _, err = m.runLoadOnceLocked(cmd, wait)
		if err == nil {
			return lines, nil
		}
	}
	return nil, err
}

func (m *Manager) runLoadOnceLocked(cmd string, wait time.Duration) ([]string, int, int, bool, bool, error) {
	if _, err := m.tr.Write(m.session.EncodeCommand(cmd)); err != nil {
		return nil, 0, 0, false, false, err
	}
	deadline := time.Now().Add(wait)
	buf := make([]byte, 8192)
	var raw strings.Builder
	totalBytes := 0
	chunks := 0
	sawEOF := false
	sawErr := false
	for time.Now().Before(deadline) {
		_ = m.tr.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, err := m.tr.Read(buf)
		if n > 0 {
			totalBytes += n
			msgs := m.session.Feed(buf[:n], true)
			for _, msg := range msgs {
				switch msg.Kind {
				case protocol.MessageLoadChunk:
					chunks++
					raw.WriteString(msg.Text)
					raw.WriteByte('\n')
				case protocol.MessageLoadEOF:
					sawEOF = true
				case protocol.MessageLoadError:
					sawErr = true
				}
			}
			if sawEOF || sawErr {
				break
			}
		}
		if err != nil {
			continue
		}
	}
	log.Printf("load %q -> bytes=%d chunks=%d eof=%v err=%v", cmd, totalBytes, chunks, sawEOF, sawErr)
	if sawErr {
		return nil, totalBytes, chunks, sawEOF, sawErr, fmt.Errorf("firmware returned load error for %q", cmd)
	}
	if !sawEOF {
		return nil, totalBytes, chunks, sawEOF, sawErr, fmt.Errorf("timed out waiting for load response for %q (bytes=%d, chunks=%d)", cmd, totalBytes, chunks)
	}
	var lines []string
	for _, l := range strings.Split(raw.String(), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	return lines, totalBytes, chunks, sawEOF, sawErr, nil
}

func (m *Manager) readMessages(wait time.Duration) []protocol.ParsedMessage {
	deadline := time.Now().Add(wait)
	buf := make([]byte, 4096)
	var out []protocol.ParsedMessage
	for time.Now().Before(deadline) {
		_ = m.tr.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		n, err := m.tr.Read(buf)
		if n > 0 {
			out = append(out, m.session.Feed(buf[:n], true)...)
			if len(out) > 0 {
				// Short tail window to collect adjacent lines
				tail := time.Now().Add(80 * time.Millisecond)
				if tail.Before(deadline) {
					deadline = tail
				}
			}
		}
		if err != nil && len(out) > 0 {
			break
		}
	}
	return out
}
