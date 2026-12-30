package machine

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/mock"
	"github.com/slaesh/carvera-bridge/internal/protocol"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

func newMockManager(t *testing.T, safeMode bool) (*mock.CarveraServer, *Manager) {
	t.Helper()
	mk, err := mock.StartCarveraServer("2.3.1c")
	if err != nil {
		t.Fatalf("start mock: %v", err)
	}
	t.Cleanup(func() { _ = mk.Close() })

	tr := transport.NewTCPTransport("tcp://" + mk.Addr())
	mgr := NewManager(tr, safeMode)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mk, mgr
}

func TestManagerFileLifecycleAndProgress(t *testing.T) {
	_, mgr := newMockManager(t, true)

	// Upload with progress callback
	data := bytes.Repeat([]byte("G1 X1 Y1 F500\n"), 45)
	var progressSeen bool
	p, md5Hex, skipped, _, err := mgr.UploadGcodeWithProgress("sub/part.nc", data, true, func(sent, total int) {
		if total == len(data) && sent > 0 {
			progressSeen = true
		}
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if p != "/sd/gcodes/part.nc" || skipped || !progressSeen || len(md5Hex) != 32 {
		t.Fatalf("unexpected upload result: path=%s skipped=%v progress=%v md5=%s", p, skipped, progressSeen, md5Hex)
	}

	// Second upload with same content skips transfer
	_, md5Hex2, skipped2, _, err := mgr.UploadGcode("part.nc", data, true)
	if err != nil || !skipped2 || md5Hex2 != md5Hex {
		t.Fatalf("expected skipped identical upload, got skipped=%v md5=%s err=%v", skipped2, md5Hex2, err)
	}

	// Download round-trip
	got, dlMD5, err := mgr.DownloadFileIfModified("/sd/gcodes/part.nc", "")
	if err != nil || !bytes.Equal(got, data) || dlMD5 != md5Hex {
		t.Fatalf("download mismatch: len=%d md5=%s err=%v", len(got), dlMD5, err)
	}

	// List files
	entries, dir, err := mgr.ListFiles("/sd/gcodes")
	if err != nil || dir != "/sd/gcodes" || len(entries) == 0 {
		t.Fatalf("ListFiles failed: dir=%s n=%d err=%v", dir, len(entries), err)
	}

	// Delete forbidden path
	if err := mgr.DeleteGcodeRecursive("/sd/config.txt", false); !errors.Is(err, ErrForbiddenPath) {
		t.Fatalf("expected ErrForbiddenPath, got %v", err)
	}

	// Override bounds & validation
	if err := mgr.SetOverride("feed", 250); err != nil {
		t.Fatalf("SetOverride feed: %v", err)
	}
	if err := mgr.SetOverride("spindle", 5); err != nil {
		t.Fatalf("SetOverride spindle: %v", err)
	}
	if err := mgr.SetOverride("laser", 100); err != nil {
		t.Fatalf("SetOverride laser: %v", err)
	}
	if err := mgr.SetOverride("unknown", 100); err == nil {
		t.Fatalf("expected error for unknown override target")
	}
}

func TestManagerRelayOwnershipBlocksConnectAndWrites(t *testing.T) {
	_, mgr := newMockManager(t, true)

	_, release, err := mgr.AcquireForRelay()
	if err != nil {
		t.Fatalf("AcquireForRelay: %v", err)
	}

	// Second acquire fails
	if _, _, err := mgr.AcquireForRelay(); !errors.Is(err, ErrBusyRelay) {
		t.Fatalf("expected ErrBusyRelay on second acquire, got %v", err)
	}

	// Connect must NOT steal ownership while relay is active
	if err := mgr.Connect(context.Background()); !errors.Is(err, ErrBusyRelay) {
		t.Fatalf("expected Connect ErrBusyRelay, got %v", err)
	}

	// Writes and Abort return ErrBusyRelay
	if err := mgr.Abort(); !errors.Is(err, ErrBusyRelay) {
		t.Fatalf("expected Abort ErrBusyRelay, got %v", err)
	}
	if _, err := mgr.SendMDI("version"); !errors.Is(err, ErrBusyRelay) {
		t.Fatalf("expected SendMDI ErrBusyRelay, got %v", err)
	}

	// Passive status decode during relay session updates snapshot (framed in Makera mode)
	mgr.ObserveRelayBytes(protocol.BuildFrame(protocol.PTypeStatusRes, []byte("<Run|MPos:1.0,2.0,3.0,0.0|WPos:0.0,0.0,0.0,0.0>\r\n")))
	snap := mgr.Snapshot()
	if snap.Status == nil || snap.Status.State != "Run" {
		t.Fatalf("expected passive status Run, got %+v", snap.Status)
	}

	release()
	if mgr.Snapshot().Owner != OwnerBridge {
		t.Fatalf("expected OwnerBridge after release, got %s", mgr.Snapshot().Owner)
	}
}

func TestManagerLogsAndAdaptivePollInterval(t *testing.T) {
	_, mgr := newMockManager(t, true)

	mgr.Logf("debug", "debug msg")
	mgr.Logf("info", "info msg")
	lvl, lines := mgr.Logs(10)
	if lvl != "info" || len(lines) == 0 {
		t.Fatalf("expected info logs, got lvl=%s lines=%v", lvl, lines)
	}

	if d := mgr.NextPollInterval(); d <= 0 {
		t.Fatalf("expected positive poll interval, got %v", d)
	}
}

func TestBackupStoreLifecycleAndErrors(t *testing.T) {
	_, mgr := newMockManager(t, true)
	dir := filepath.Join(t.TempDir(), "backups")
	store := NewBackupStore(dir)

	if _, _, err := store.ReadZIP("missing"); !errors.Is(err, ErrBackupNotFound) {
		t.Fatalf("expected ErrBackupNotFound, got %v", err)
	}

	rec, err := store.Start(mgr)
	if err != nil {
		t.Fatalf("store.Start: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := store.Get(rec.ID)
		if !ok {
			t.Fatalf("backup %s vanished", rec.ID)
		}
		if cur.Status == BackupStatusCompleted {
			meta, zipData, err := store.ReadZIP(rec.ID)
			if err != nil || len(zipData) == 0 || meta.SHA256 == "" {
				t.Fatalf("ReadZIP failed: err=%v len=%d sha=%s", err, len(zipData), meta.SHA256)
			}
			if list := store.List(); len(list) == 0 {
				t.Fatalf("expected non-empty backup list")
			}
			return
		}
		if cur.Status == BackupStatusFailed {
			t.Fatalf("backup failed: %s", cur.Error)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("backup %s did not complete in time", rec.ID)
}

func TestManagerHoldGuardAndPriorityRealtime(t *testing.T) {
	mk, mgr := newMockManager(t, true)

	// SendRealtime ('!' / '~') must bypass opMu immediately even while another op holds it.
	mgr.opMu.Lock()
	done := make(chan error, 1)
	go func() {
		done <- mgr.SendRealtime('!')
	}()
	select {
	case err := <-done:
		mgr.opMu.Unlock()
		if err != nil {
			t.Fatalf("SendRealtime('!') while opMu locked failed: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		mgr.opMu.Unlock()
		t.Fatal("SendRealtime('!') blocked on opMu")
	}

	// Poll status so Manager observes Hold state from mock.
	if err := mgr.PollStatus(); err != nil {
		t.Fatalf("PollStatus: %v", err)
	}
	if mk.State() != "Hold" || !mgr.isHeld() {
		t.Fatalf("expected Hold state, mock=%s held=%v", mk.State(), mgr.isHeld())
	}

	// Non-diagnostic commands fail fast with ErrMachineInHold.
	if _, _, err := mgr.ListFiles("/sd/gcodes"); !errors.Is(err, ErrMachineInHold) {
		t.Fatalf("expected ErrMachineInHold for ListFiles, got %v", err)
	}
	if _, _, _, _, err := mgr.UploadGcode("test.nc", []byte("G0 X0\n"), false); !errors.Is(err, ErrMachineInHold) {
		t.Fatalf("expected ErrMachineInHold for UploadGcode, got %v", err)
	}
	if err := mgr.DeleteGcode("/sd/gcodes/test.nc"); !errors.Is(err, ErrMachineInHold) {
		t.Fatalf("expected ErrMachineInHold for DeleteGcode, got %v", err)
	}
	if err := mgr.MakeDir("/sd/gcodes/sub"); !errors.Is(err, ErrMachineInHold) {
		t.Fatalf("expected ErrMachineInHold for MakeDir, got %v", err)
	}
	if err := mgr.PlayJob("/sd/gcodes/test.nc", false); !errors.Is(err, ErrMachineInHold) {
		t.Fatalf("expected ErrMachineInHold for PlayJob, got %v", err)
	}
	if _, err := mgr.SendMDI("echo hi"); !errors.Is(err, ErrMachineInHold) {
		t.Fatalf("expected ErrMachineInHold for SendMDI(echo), got %v", err)
	}

	// Resume ('~') succeeds and clears Hold.
	if err := mgr.SendRealtime('~'); err != nil {
		t.Fatalf("SendRealtime('~'): %v", err)
	}
	if err := mgr.PollStatus(); err != nil {
		t.Fatalf("PollStatus after resume: %v", err)
	}
	if mgr.isHeld() {
		t.Fatalf("expected Hold cleared after resume")
	}
}
