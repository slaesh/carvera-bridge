package machine

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/xmodem"
)

const (
	FirmwareStatusPending   = "pending"
	FirmwareStatusRunning   = "running"
	FirmwareStatusCompleted = "completed"
	FirmwareStatusFailed    = "failed"

	FirmwarePhaseQueued       = "queued"
	FirmwarePhaseBackup       = "backup"
	FirmwarePhaseUploading    = "uploading"
	FirmwarePhaseVerifying    = "verifying"
	FirmwarePhaseSwapping     = "swapping"
	FirmwarePhaseResetting    = "resetting"
	FirmwarePhaseReconnecting = "reconnecting"
	FirmwarePhaseDone         = "done"
	FirmwarePhaseFailed       = "failed"

	FirmwareStagingPath = "/sd/firmware.new"
	FirmwareTargetPath  = "/sd/firmware.bin"
	FirmwareBackupPath  = "/sd/firmware.old"

	// MaxFirmwareBytes caps firmware uploads at 1 MiB (LPC1768/1769 flash is 512 KiB).
	MaxFirmwareBytes = 1 << 20

	maxStoredFirmwareJobs = 20
	defaultPostResetDelay = 8 * time.Second
	defaultReconnectWait  = 60 * time.Second
)

var (
	ErrFirmwareNotIdle = errors.New("machine must be Idle before updating firmware")
	ErrFirmwareVerify  = errors.New("firmware read-back verification failed")
	ErrFirmwareInvalid = errors.New("invalid firmware image or checksum")
)

type FirmwareUpdateOptions struct {
	Backup           bool
	Reset            bool
	ExpectedMD5      string
	ExpectedSHA256   string
	PostResetDelay   time.Duration
	ReconnectTimeout time.Duration
}

type FirmwareUpdateRecord struct {
	ID              string
	Status          string
	Phase           string
	StartedAt       time.Time
	FinishedAt      *time.Time
	SizeBytes       int64
	MD5             string
	SHA256          string
	Verified        bool
	BackupJobID     string
	PreviousVersion string
	NewVersion      string
	ProgressPct     int
	Error           string
}

func (r *FirmwareUpdateRecord) clone() FirmwareUpdateRecord {
	cp := *r
	if r.FinishedAt != nil {
		t := *r.FinishedAt
		cp.FinishedAt = &t
	}
	return cp
}

// SafeMode reports whether the bridge's safe-mode guard is currently active.
func (m *Manager) SafeMode() bool {
	return m.safeMode
}

func (m *Manager) checkIdleForFirmwareUpdate() error {
	if err := m.checkWritable(); err != nil {
		return err
	}
	if err := m.checkNotHeld(); err != nil {
		return err
	}
	m.mu.Lock()
	st := m.status
	m.mu.Unlock()
	if st == nil || st.State == "" {
		if err := m.PollStatus(); err != nil {
			return fmt.Errorf("%w (could not determine machine state: %v)", ErrFirmwareNotIdle, err)
		}
		m.mu.Lock()
		st = m.status
		m.mu.Unlock()
	}
	if st == nil || st.State == "" || !strings.EqualFold(st.State, "Idle") {
		state := "unknown"
		if st != nil && st.State != "" {
			state = st.State
		}
		return fmt.Errorf("%w (current state: %s)", ErrFirmwareNotIdle, state)
	}
	return nil
}

func validateFirmwareData(data []byte, opts FirmwareUpdateOptions) (string, string, error) {
	if len(data) == 0 {
		return "", "", fmt.Errorf("%w: empty firmware payload", ErrFirmwareInvalid)
	}
	if len(data) > MaxFirmwareBytes {
		return "", "", fmt.Errorf("%w: firmware exceeds %d bytes", ErrFirmwareInvalid, MaxFirmwareBytes)
	}
	md5Sum := md5.Sum(data)
	md5Hex := hex.EncodeToString(md5Sum[:])
	shaSum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(shaSum[:])

	if exp := strings.ToLower(strings.TrimSpace(opts.ExpectedMD5)); exp != "" {
		if len(exp) != 32 || exp != md5Hex {
			return md5Hex, shaHex, fmt.Errorf("%w: expected md5 %s, got %s", ErrFirmwareInvalid, exp, md5Hex)
		}
	}
	if exp := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256)); exp != "" {
		if len(exp) != 64 || exp != shaHex {
			return md5Hex, shaHex, fmt.Errorf("%w: expected sha256 %s, got %s", ErrFirmwareInvalid, exp, shaHex)
		}
	}
	return md5Hex, shaHex, nil
}

// InstallFirmware uploads `data` to /sd/firmware.new, reads it back to verify exact byte/MD5/SHA-256
// equality, atomically swaps /sd/firmware.bin -> /sd/firmware.old and /sd/firmware.new -> /sd/firmware.bin,
// and optionally issues `reset` and waits for the machine to reconnect.
func (m *Manager) InstallFirmware(
	data []byte,
	opts FirmwareUpdateOptions,
	onPhase func(phase string, progressPct int),
	onVerified func(verified bool),
) (newVersion string, err error) {
	emit := func(phase string, pct int) {
		if onPhase != nil {
			onPhase(phase, pct)
		}
	}

	md5Hex, shaHex, err := validateFirmwareData(data, opts)
	if err != nil {
		return "", err
	}
	if err := m.checkIdleForFirmwareUpdate(); err != nil {
		return "", err
	}

	// Hold opMu and OwnerTransfer atomically across upload -> verify -> swap -> reset
	// so no relay client or REST command can interleave mid-flash.
	m.opMu.Lock()
	if err := m.checkWritable(); err != nil {
		m.opMu.Unlock()
		return "", err
	}
	m.mu.Lock()
	m.owner = OwnerTransfer
	m.mu.Unlock()
	released := false
	releaseOwner := func() {
		if released {
			return
		}
		released = true
		m.drainAndResetLocked()
		m.mu.Lock()
		if m.owner == OwnerTransfer {
			m.owner = OwnerBridge
		}
		m.mu.Unlock()
		m.opMu.Unlock()
	}
	defer releaseOwner()

	// 1. Upload to staging path (/sd/firmware.new)
	m.Logf("info", "firmware update: uploading %d bytes (md5=%s, sha256=%s) to %s", len(data), md5Hex, shaHex[:12], FirmwareStagingPath)
	tUpload := time.Now()
	emit(FirmwarePhaseUploading, 0)
	if err := m.uploadRawSDLocked(FirmwareStagingPath, data, func(sent, total int) {
		pct := 0
		if total > 0 {
			pct = (sent * 100) / total
			if pct > 100 {
				pct = 100
			}
		}
		emit(FirmwarePhaseUploading, pct)
	}); err != nil {
		m.Logf("error", "firmware update: upload to %s failed after %s: %v", FirmwareStagingPath, time.Since(tUpload).Round(time.Millisecond), err)
		return "", fmt.Errorf("upload %s: %w", FirmwareStagingPath, err)
	}
	m.Logf("info", "firmware update: upload to %s finished in %s", FirmwareStagingPath, time.Since(tUpload).Round(time.Millisecond))

	// 2. Read back /sd/firmware.new and verify exact bytes + hashes.
	//    Never touch /sd/firmware.bin if verification fails.
	m.Logf("info", "firmware update: reading back %s for verification", FirmwareStagingPath)
	tVerify := time.Now()
	emit(FirmwarePhaseVerifying, 0)
	readBack, err := m.downloadRawSDLocked(FirmwareStagingPath)
	if err != nil {
		m.Logf("error", "firmware update: read-back of %s failed (%v); removing staging file", FirmwareStagingPath, err)
		m.bestEffortRemoveSDLocked(FirmwareStagingPath)
		return "", fmt.Errorf("read-back %s: %w", FirmwareStagingPath, err)
	}
	rbMD5Sum := md5.Sum(readBack)
	rbMD5 := hex.EncodeToString(rbMD5Sum[:])
	rbSHASum := sha256.Sum256(readBack)
	rbSHA := hex.EncodeToString(rbSHASum[:])
	if len(readBack) != len(data) || !bytes.Equal(readBack, data) || rbMD5 != md5Hex || rbSHA != shaHex {
		m.Logf("error", "firmware update: verification MISMATCH (uploaded %dB md5=%s != read-back %dB md5=%s); removing %s", len(data), md5Hex, len(readBack), rbMD5, FirmwareStagingPath)
		m.bestEffortRemoveSDLocked(FirmwareStagingPath)
		return "", fmt.Errorf("%w: uploaded %dB (md5=%s) != read-back %dB (md5=%s)",
			ErrFirmwareVerify, len(data), md5Hex, len(readBack), rbMD5)
	}
	if onVerified != nil {
		onVerified(true)
	}
	emit(FirmwarePhaseVerifying, 100)
	m.Logf("info", "firmware update: verification OK (%d bytes, md5=%s, took %s)", len(readBack), rbMD5, time.Since(tVerify).Round(time.Millisecond))

	// 3. Swap: remove old .old, move current firmware.bin -> firmware.old, move firmware.new -> firmware.bin.
	//    Smoothieware FATFS `mv` does not overwrite an existing destination file.
	//    `mv` uses Makera load framing (PTYPE_LOAD_FINISH / PTYPE_LOAD_ERROR).
	emit(FirmwarePhaseSwapping, 0)
	m.Logf("info", "firmware update: swapping files (rm %s, mv %s -> %s, mv %s -> %s)", FirmwareBackupPath, FirmwareTargetPath, FirmwareBackupPath, FirmwareStagingPath, FirmwareTargetPath)
	m.bestEffortRemoveSDLocked(FirmwareBackupPath)
	if err := m.moveSDLocked(FirmwareTargetPath, FirmwareBackupPath); err != nil {
		m.Logf("warn", "firmware swap: move %s -> %s skipped (%v)", FirmwareTargetPath, FirmwareBackupPath, err)
	}
	if err := m.moveSDLocked(FirmwareStagingPath, FirmwareTargetPath); err != nil {
		m.Logf("error", "firmware update: swap %s -> %s failed: %v", FirmwareStagingPath, FirmwareTargetPath, err)
		return "", fmt.Errorf("swap %s -> %s: %w", FirmwareStagingPath, FirmwareTargetPath, err)
	}
	emit(FirmwarePhaseSwapping, 100)
	m.Logf("info", "firmware update: swap complete (%s is now staged for flashing)", FirmwareTargetPath)

	if !opts.Reset {
		m.Logf("info", "firmware update: reset=false; reboot manually to flash %s", FirmwareTargetPath)
		// Not yet rebooted/flashed, so leave newVersion empty.
		return "", nil
	}

	// 4. Issue `reset`, wait past the firmware's 3s reset delay + bootloader window,
	//    then reconnect and actively verify `version` + `?` status respond.
	//    Keep opMu + OwnerTransfer held continuously so the background reconnect loop,
	//    TCP relay clients, and REST calls cannot touch the port during reboot/flashing.
	emit(FirmwarePhaseResetting, 0)
	m.Logf("info", "firmware update: sending reset command")
	_, _ = m.execCommandLocked("reset", 1000*time.Millisecond)

	emit(FirmwarePhaseReconnecting, 0)
	_ = m.Close()

	postDelay := opts.PostResetDelay
	if postDelay <= 0 {
		postDelay = defaultPostResetDelay
	}
	waitDur := opts.ReconnectTimeout
	if waitDur <= 0 {
		waitDur = defaultReconnectWait
	}
	m.Logf("info", "firmware update: waiting %s for reset/bootloader before reconnecting (timeout=%s)", postDelay, waitDur)
	time.Sleep(postDelay)

	deadline := time.Now().Add(waitDur)
	attempt := 0
	var lastErr error
	for time.Now().Before(deadline) {
		attempt++
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		lastErr = m.connectLocked(ctx, true)
		cancel()
		if lastErr == nil {
			// FTDI USB tty never vanishes during LPC1768 reboot, and connectLocked tolerates
			// probe failures — actively verify the new firmware responds to `version` and `?`.
			ver := m.verifyFirmwareAliveLocked()
			if ver != "" {
				if m.verifyStatusAtCurrentBaudLocked() {
					m.Logf("info", "firmware update: reconnected after reset on attempt %d (fw=%s)", attempt, ver)
					emit(FirmwarePhaseDone, 100)
					return ver, nil
				}
				lastErr = errors.New("firmware did not answer status query (?) after reset")
			} else {
				lastErr = errors.New("firmware did not answer version query after reset")
			}
			_ = m.Close()
		}
		if attempt == 1 || attempt%5 == 0 {
			m.Logf("info", "firmware update: reconnect attempt %d waiting (%v)", attempt, lastErr)
		}
		time.Sleep(500 * time.Millisecond)
	}
	m.Logf("error", "firmware update: reconnect timed out after %s (%d attempts): %v", waitDur, attempt, lastErr)
	return "", fmt.Errorf("firmware flashed to %s, but reconnect timed out after %s: %w", FirmwareTargetPath, waitDur, lastErr)
}

func (m *Manager) verifyFirmwareAliveLocked() string {
	lines, err := m.execCommandLocked("version", 1500*time.Millisecond)
	if err != nil {
		return ""
	}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		lower := strings.ToLower(l)
		if !strings.HasPrefix(lower, "version") {
			continue
		}
		rest := strings.TrimSpace(l[len("version"):])
		rest = strings.TrimLeft(rest, ":= ")
		if rest == "" {
			continue
		}
		// Keep /api/v1/info immediately consistent after reboot.
		m.mu.Lock()
		m.fwVer = rest
		m.mu.Unlock()
		return rest
	}
	return ""
}

func (m *Manager) uploadRawSDLocked(target string, data []byte, onProgress func(sent, total int)) error {
	if _, err := m.tr.Write(m.session.EncodeFileCommand("upload " + protocol.EscapePath(target))); err != nil {
		return err
	}
	_, err := xmodem.SendFramed(m.tr, data, onProgress)
	m.drainAndResetLocked()
	return err
}

func (m *Manager) downloadRawSDLocked(target string) ([]byte, error) {
	if _, err := m.tr.Write(m.session.EncodeFileCommand("download " + protocol.EscapePath(target))); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	_, _, err := xmodem.RecvFramedIfModified(m.tr, &buf, "", nil)
	m.drainAndResetLocked()
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (m *Manager) moveSDLocked(src, dst string) error {
	cmd := "mv " + protocol.EscapePath(src) + " " + protocol.EscapePath(dst)
	_, err := m.execLoadCommandLocked(cmd, 2500*time.Millisecond)
	return err
}

func (m *Manager) bestEffortRemoveSDLocked(target string) {
	cmd := "rm " + protocol.EscapePath(target) + " -e"
	_, _ = m.execCommandLocked(cmd, 1500*time.Millisecond)
}

// FirmwareUpdateStore manages asynchronous and synchronous firmware update jobs.
type FirmwareUpdateStore struct {
	mu      sync.Mutex
	jobs    map[string]*FirmwareUpdateRecord
	order   []string
	running bool
}

func NewFirmwareUpdateStore() *FirmwareUpdateStore {
	return &FirmwareUpdateStore{
		jobs: make(map[string]*FirmwareUpdateRecord),
	}
}

func newFirmwareUpdateID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("fw-%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

func (s *FirmwareUpdateStore) createJob(mgr *Manager, data []byte, opts FirmwareUpdateOptions) (FirmwareUpdateRecord, error) {
	md5Hex, shaHex, err := validateFirmwareData(data, opts)
	if err != nil {
		return FirmwareUpdateRecord{}, err
	}
	if err := mgr.checkIdleForFirmwareUpdate(); err != nil {
		return FirmwareUpdateRecord{}, err
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return FirmwareUpdateRecord{}, ErrBusyXfer
	}
	id := newFirmwareUpdateID()
	rec := &FirmwareUpdateRecord{
		ID:              id,
		Status:          FirmwareStatusPending,
		Phase:           FirmwarePhaseQueued,
		StartedAt:       time.Now().UTC(),
		SizeBytes:       int64(len(data)),
		MD5:             md5Hex,
		SHA256:          shaHex,
		PreviousVersion: mgr.Snapshot().FirmwareVersion,
	}
	s.jobs[id] = rec
	s.order = append([]string{id}, s.order...)
	s.running = true
	s.pruneLocked()
	initial := rec.clone()
	s.mu.Unlock()
	return initial, nil
}

// Start queues and executes a firmware update asynchronously.
func (s *FirmwareUpdateStore) Start(mgr *Manager, backups *BackupStore, data []byte, opts FirmwareUpdateOptions) (FirmwareUpdateRecord, error) {
	rec, err := s.createJob(mgr, data, opts)
	if err != nil {
		return FirmwareUpdateRecord{}, err
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	go s.run(mgr, backups, rec.ID, cp, opts)
	return rec, nil
}

// RunSync executes a firmware update synchronously and returns the final job record.
func (s *FirmwareUpdateStore) RunSync(mgr *Manager, backups *BackupStore, data []byte, opts FirmwareUpdateOptions) (FirmwareUpdateRecord, error) {
	rec, err := s.createJob(mgr, data, opts)
	if err != nil {
		return FirmwareUpdateRecord{}, err
	}
	s.run(mgr, backups, rec.ID, data, opts)
	final, _ := s.Get(rec.ID)
	if final.Status == FirmwareStatusFailed {
		return final, errors.New(final.Error)
	}
	return final, nil
}

func (s *FirmwareUpdateStore) run(mgr *Manager, backups *BackupStore, id string, data []byte, opts FirmwareUpdateOptions) {
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	s.update(id, func(r *FirmwareUpdateRecord) {
		r.Status = FirmwareStatusRunning
	})

	var runErr error
	prevVer := mgr.Snapshot().FirmwareVersion
	mgr.Logf("info", "firmware update job %s started (size=%d, backup=%t, reset=%t, previousVersion=%q)", id, len(data), opts.Backup, opts.Reset, prevVer)
	if opts.Backup && backups != nil {
		s.update(id, func(r *FirmwareUpdateRecord) {
			r.Phase = FirmwarePhaseBackup
			r.ProgressPct = 0
		})
		mgr.Logf("info", "firmware update job %s: creating pre-update backup", id)
		bkp, err := backups.RunSync(mgr)
		if err != nil {
			runErr = fmt.Errorf("pre-update backup failed: %w", err)
			mgr.Logf("error", "firmware update job %s: %v", id, runErr)
		} else {
			mgr.Logf("info", "firmware update job %s: pre-update backup completed (%s, %d bytes)", id, bkp.ID, bkp.SizeBytes)
			s.update(id, func(r *FirmwareUpdateRecord) {
				r.BackupJobID = bkp.ID
			})
		}
	}

	var newVer string
	if runErr == nil {
		newVer, runErr = mgr.InstallFirmware(
			data,
			opts,
			func(phase string, pct int) {
				s.update(id, func(r *FirmwareUpdateRecord) {
					r.Phase = phase
					r.ProgressPct = pct
				})
			},
			func(verified bool) {
				s.update(id, func(r *FirmwareUpdateRecord) {
					r.Verified = verified
				})
			},
		)
	}

	finished := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.jobs[id]
	if !ok {
		return
	}
	rec.FinishedAt = &finished
	if runErr != nil {
		rec.Status = FirmwareStatusFailed
		rec.Phase = FirmwarePhaseFailed
		rec.Error = runErr.Error()
		mgr.Logf("error", "firmware update job %s failed: %v", id, runErr)
		return
	}
	rec.Status = FirmwareStatusCompleted
	rec.Phase = FirmwarePhaseDone
	rec.NewVersion = newVer
	rec.ProgressPct = 100
	mgr.Logf("info", "firmware update job %s completed (%d bytes, md5=%s, newVersion=%q, backup=%q)", id, rec.SizeBytes, rec.MD5, rec.NewVersion, rec.BackupJobID)
}

func (s *FirmwareUpdateStore) update(id string, fn func(r *FirmwareUpdateRecord)) {
	s.mu.Lock()
	if rec, ok := s.jobs[id]; ok {
		fn(rec)
	}
	s.mu.Unlock()
}

func (s *FirmwareUpdateStore) List() []FirmwareUpdateRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]FirmwareUpdateRecord, 0, len(s.order))
	for _, id := range s.order {
		if rec, ok := s.jobs[id]; ok {
			out = append(out, rec.clone())
		}
	}
	return out
}

func (s *FirmwareUpdateStore) Get(id string) (FirmwareUpdateRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.jobs[id]
	if !ok {
		return FirmwareUpdateRecord{}, false
	}
	return rec.clone(), true
}

func (s *FirmwareUpdateStore) pruneLocked() {
	for len(s.order) > maxStoredFirmwareJobs {
		lastID := s.order[len(s.order)-1]
		s.order = s.order[:len(s.order)-1]
		delete(s.jobs, lastID)
	}
}
