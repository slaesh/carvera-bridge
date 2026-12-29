package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/slaesh/carvera-bridge/internal/api"
	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/mock"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

func setupTestBridge(t *testing.T, token string) (*mock.CarveraServer, *machine.Manager, *httptest.Server) {
	t.Helper()
	mk, err := mock.StartCarveraServer("2.3.1c")
	if err != nil {
		t.Fatalf("start mock: %v", err)
	}
	t.Cleanup(func() { _ = mk.Close() })

	tr := transport.NewTCPTransport("tcp://" + mk.Addr())
	mgr := machine.NewManager(tr, true)
	if err := mgr.Connect(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	srv := api.NewServer(mgr, api.Config{Token: token, Name: "TestBridge"})
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	return mk, mgr, hs
}

func TestEndToEndWorkflowAndSafety(t *testing.T) {
	const token = "secret-token"
	mk, mgr, hs := setupTestBridge(t, token)

	// 1. Health & Info (no auth)
	res, err := http.Get(hs.URL + "/api/v1/info")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("info failed: %v %v", err, res)
	}
	var info map[string]any
	_ = json.NewDecoder(res.Body).Decode(&info)
	_ = res.Body.Close()
	if info["firmwareVersion"] != "2.3.1c" {
		t.Fatalf("unexpected fwVersion: %+v", info)
	}

	// 2. Auth guard on mutating endpoint
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/job/abort", nil)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", res.StatusCode)
	}
	_ = res.Body.Close()

	// 3. Upload G-code -> MD5 skip on second upload
	gcode := []byte("G90 G21\nG0 X10 Y10\nM30\n")
	doUpload := func() map[string]any {
		req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/files/upload?name=test.nc", bytes.NewReader(gcode))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("upload failed: %v %v", err, res)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return out
	}
	first := doUpload()
	if first["skipped"] != false {
		t.Fatalf("first upload should not be skipped: %+v", first)
	}
	second := doUpload()
	if second["skipped"] != true {
		t.Fatalf("second identical upload should be skipped: %+v", second)
	}

	// 4. Play -> Poll -> Pause -> Resume -> Abort
	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/job/play", strings.NewReader(`{"path":"/sd/gcodes/test.nc"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != 200 {
		t.Fatalf("play status=%d", res.StatusCode)
	}
	_ = res.Body.Close()
	if mk.State() != "Run" {
		t.Fatalf("expected mock state Run, got %s", mk.State())
	}

	if err := mgr.PollStatus(); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if mgr.Snapshot().Status == nil || mgr.Snapshot().Status.State != "Run" {
		t.Fatalf("expected polled state Run, got %+v", mgr.Snapshot().Status)
	}

	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/job/pause", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	_ = res.Body.Close()
	if mk.State() != "Hold" {
		t.Fatalf("expected Hold, got %s", mk.State())
	}

	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/job/abort", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	_ = res.Body.Close()
	if mk.State() != "Idle" {
		t.Fatalf("expected Idle after abort, got %s", mk.State())
	}

	// 5. Safety: deleting /sd/config.txt MUST return 403
	req, _ = http.NewRequest(http.MethodDelete, hs.URL+"/api/v1/files?path=/sd/config.txt", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 deleting config.txt, got %d", res.StatusCode)
	}
	_ = res.Body.Close()

	// 6a. Synchronous Backup ZIP (?async=false) contains config.txt & SHA256SUMS
	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/backup?async=false", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("sync backup status=%d", res.StatusCode)
	}
	zipBytes, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("invalid sync backup zip: %v", err)
	}
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
	}
	for _, reqName := range []string{"version.txt", "sd_listing.txt", "config.txt", "SHA256SUMS"} {
		if !found[reqName] {
			t.Fatalf("sync backup zip missing %s (got %+v)", reqName, found)
		}
	}

	// 6b. Default Asynchronous Backup (202 -> poll -> completed -> download ZIP)
	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/backup", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("async backup expected 202, got %d", res.StatusCode)
	}
	var job map[string]any
	_ = json.NewDecoder(res.Body).Decode(&job)
	_ = res.Body.Close()
	jobID, _ := job["id"].(string)
	if jobID == "" {
		t.Fatalf("async backup missing id: %+v", job)
	}

	// Poll until completed
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		req, _ = http.NewRequest(http.MethodGet, hs.URL+"/api/v1/backups/"+jobID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, _ = http.DefaultClient.Do(req)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("get backup status=%d", res.StatusCode)
		}
		job = map[string]any{}
		_ = json.NewDecoder(res.Body).Decode(&job)
		_ = res.Body.Close()
		if job["status"] == "completed" {
			break
		}
		if job["status"] == "failed" {
			t.Fatalf("async backup failed: %+v", job)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job["status"] != "completed" {
		t.Fatalf("async backup did not complete in time: %+v", job)
	}

	// Download ZIP
	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/api/v1/backups/"+jobID+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("download backup status=%d", res.StatusCode)
	}
	asyncZip, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	azr, err := zip.NewReader(bytes.NewReader(asyncZip), int64(len(asyncZip)))
	if err != nil {
		t.Fatalf("invalid async backup zip: %v", err)
	}
	asyncFound := map[string]bool{}
	for _, f := range azr.File {
		asyncFound[f.Name] = true
	}
	for _, reqName := range []string{"version.txt", "sd_listing.txt", "config.txt", "SHA256SUMS"} {
		if !asyncFound[reqName] {
			t.Fatalf("async backup zip missing %s (got %+v)", reqName, asyncFound)
		}
	}

	// Unknown job ID returns 404
	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/api/v1/backups/does-not-exist", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown backup, got %d", res.StatusCode)
	}
	_ = res.Body.Close()

	// List backups contains the job
	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/api/v1/backups", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list backups status=%d", res.StatusCode)
	}
	var listResp map[string]any
	_ = json.NewDecoder(res.Body).Decode(&listResp)
	_ = res.Body.Close()
	jobsList, _ := listResp["jobs"].([]any)
	if len(jobsList) < 1 {
		t.Fatalf("expected at least 1 backup job in list, got %+v", listResp)
	}

	// 7. Relay ownership returns 409 Conflict on REST writes
	_, release, err := mgr.AcquireForRelay()
	if err != nil {
		t.Fatalf("acquire relay: %v", err)
	}
	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/job/abort", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 while relay owns transport, got %d", res.StatusCode)
	}
	_ = res.Body.Close()
	release()
}
