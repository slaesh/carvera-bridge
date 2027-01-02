package api_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/api"
	"github.com/slaesh/carvera-bridge/internal/api/generated"
	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/mock"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

func TestFirmwareUpdateSafeModeChecksumAndAsyncLifecycle(t *testing.T) {
	mk, err := mock.StartCarveraServer("2.3.1c-ctrlprio")
	if err != nil {
		t.Fatalf("start mock: %v", err)
	}
	defer mk.Close()

	oldFW := []byte("OLD-FIRMWARE-BYTES-0001")
	newFW := bytes.Repeat([]byte("NEW-FIRMWARE-IMAGE-BLOCK-"), 64)
	newMD5Sum := md5.Sum(newFW)
	newMD5 := hex.EncodeToString(newMD5Sum[:])
	newSHASum := sha256.Sum256(newFW)
	newSHA := hex.EncodeToString(newSHASum[:])

	mk.SetFile("/sd/firmware.bin", oldFW)
	mk.SetFile("/sd/FIRMWARE.CUR", oldFW)
	mk.SetFile("/sd/config.txt", []byte("uart.baud_rate 1500000\n"))
	mk.SetFile("/sd/config.default", []byte("uart.baud_rate 115200\n"))

	tr := transport.NewTCPTransport("tcp://" + mk.Addr())
	mgr := machine.NewManager(tr, true) // safeMode = true
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer mgr.Close()
	if err := mgr.PollStatus(); err != nil {
		t.Fatalf("poll status: %v", err)
	}

	srv := api.NewServer(mgr, api.Config{
		Token:     "test-token",
		Name:      "TestBridge",
		BackupDir: t.TempDir(),
	})

	doReq := func(method, target string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/octet-stream")
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Safe mode rejects update without confirm=true.
	res := doReq(http.MethodPost, "/api/v1/firmware/update", newFW)
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without confirm=true in safe mode, got %d (%s)", res.Code, res.Body.String())
	}

	// 2. Bad expectedMd5 and invalid bool query param reject before touching SD card.
	res = doReq(http.MethodPost, "/api/v1/firmware/update?confirm=true&expectedMd5=00000000000000000000000000000000", newFW)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad expectedMd5, got %d (%s)", res.Code, res.Body.String())
	}
	res = doReq(http.MethodPost, "/api/v1/firmware/update?confirm=true&reset=flase", newFW)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid bool query param reset=flase, got %d (%s)", res.Code, res.Body.String())
	}

	// 3. Async update with backup=true, reset=true, valid expectedMd5 & expectedSha256.
	res = doReq(
		http.MethodPost,
		"/api/v1/firmware/update?confirm=true&async=true&backup=true&reset=true&expectedMd5="+newMD5+"&expectedSha256="+newSHA,
		newFW,
	)
	if res.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for async firmware update, got %d (%s)", res.Code, res.Body.String())
	}
	var job generated.FirmwareUpdateJob
	if err := json.Unmarshal(res.Body.Bytes(), &job); err != nil {
		t.Fatalf("unmarshal 202 job: %v", err)
	}
	if job.Id == "" {
		t.Fatalf("expected non-empty job id")
	}

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		g := doReq(http.MethodGet, "/api/v1/firmware/updates/"+job.Id, nil)
		if g.Code != http.StatusOK {
			t.Fatalf("GET job returned %d: %s", g.Code, g.Body.String())
		}
		if err := json.Unmarshal(g.Body.Bytes(), &job); err != nil {
			t.Fatalf("unmarshal job poll: %v", err)
		}
		if job.Status == generated.Completed || job.Status == generated.Failed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job.Status != generated.Completed {
		t.Fatalf("expected completed firmware update, got status=%s phase=%s err=%v", job.Status, job.Phase, job.Error)
	}
	if !job.Verified {
		t.Fatalf("expected verified=true")
	}
	if job.BackupJobId == nil || *job.BackupJobId == "" {
		t.Fatalf("expected backupJobId to be set")
	}
	if job.Md5 == nil || *job.Md5 != newMD5 {
		t.Fatalf("expected md5=%s, got %v", newMD5, job.Md5)
	}
	if job.Sha256 == nil || *job.Sha256 != newSHA {
		t.Fatalf("expected sha256=%s, got %v", newSHA, job.Sha256)
	}
	if job.NewVersion == nil || *job.NewVersion != "2.3.1c-ctrlprio" {
		t.Fatalf("expected newVersion=2.3.1c-ctrlprio after reconnect, got %v", job.NewVersion)
	}

	// Verify SD card swap: firmware.bin has newFW, firmware.old has oldFW, firmware.new is gone.
	if got, ok := mk.GetFile("/sd/firmware.bin"); !ok || !bytes.Equal(got, newFW) {
		t.Fatalf("expected /sd/firmware.bin to contain newFW")
	}
	if got, ok := mk.GetFile("/sd/firmware.old"); !ok || !bytes.Equal(got, oldFW) {
		t.Fatalf("expected /sd/firmware.old to contain oldFW")
	}
	if _, ok := mk.GetFile("/sd/firmware.new"); ok {
		t.Fatalf("expected /sd/firmware.new to be moved away")
	}

	// 4. Synchronous update (async=false, backup=false, reset=false) returns 200 OK with empty newVersion.
	fw2 := []byte("SECOND-FIRMWARE-BYTES-0002")
	res = doReq(http.MethodPost, "/api/v1/firmware/update?confirm=true&async=false&backup=false&reset=false", fw2)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200 for sync firmware update, got %d (%s)", res.Code, res.Body.String())
	}
	var syncJob generated.FirmwareUpdateJob
	if err := json.Unmarshal(res.Body.Bytes(), &syncJob); err != nil {
		t.Fatalf("unmarshal sync job: %v", err)
	}
	if syncJob.Status != generated.Completed || !syncJob.Verified {
		t.Fatalf("expected completed+verified sync job, got %+v", syncJob)
	}
	if syncJob.NewVersion != nil && *syncJob.NewVersion != "" {
		t.Fatalf("expected empty newVersion when reset=false, got %q", *syncJob.NewVersion)
	}

	// 5. Empty payload -> 400, > 1 MiB -> 413.
	if r := doReq(http.MethodPost, "/api/v1/firmware/update?confirm=true", nil); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty firmware payload, got %d", r.Code)
	}
	oversized := bytes.Repeat([]byte{0xAA}, machine.MaxFirmwareBytes+1)
	if r := doReq(http.MethodPost, "/api/v1/firmware/update?confirm=true", oversized); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized firmware payload, got %d", r.Code)
	}

	// 6. Machine not Idle (Run) -> 409.
	if _, err := mgr.SendMDI("play /sd/gcodes/dummy.nc"); err != nil {
		t.Fatalf("mock play: %v", err)
	}
	if err := mgr.PollStatus(); err != nil {
		t.Fatalf("poll Run status: %v", err)
	}
	if r := doReq(http.MethodPost, "/api/v1/firmware/update?confirm=true", fw2); r.Code != http.StatusConflict {
		t.Fatalf("expected 409 when machine is not Idle, got %d (%s)", r.Code, r.Body.String())
	}

	// 7. List endpoint returns both jobs (newest first).
	listRes := doReq(http.MethodGet, "/api/v1/firmware/updates", nil)
	if listRes.Code != http.StatusOK {
		t.Fatalf("expected 200 for list, got %d", listRes.Code)
	}
	var listResp generated.FirmwareUpdateListResponse
	if err := json.Unmarshal(listRes.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listResp.Jobs) != 2 || listResp.Jobs[0].Id != syncJob.Id {
		t.Fatalf("expected 2 jobs newest first, got %+v", listResp.Jobs)
	}
}
