package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAllRestEndpointsAndAsyncUpload(t *testing.T) {
	const token = "ep-secret"
	_, _, hs := setupTestBridge(t, token)

	doJSON := func(method, path, body string) *http.Response {
		t.Helper()
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, hs.URL+path, r)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		return res
	}

	// GET /api/v1/status
	res := doJSON(http.MethodGet, "/api/v1/status", "")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /status = %d", res.StatusCode)
	}

	// GET /api/v1/files
	res = doJSON(http.MethodGet, "/api/v1/files?dir=/sd/gcodes", "")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /files = %d", res.StatusCode)
	}

	// Async upload -> poll until done
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/files/upload?name=async_test.nc&async=true", strings.NewReader("G90\nG0 X1 Y2\nM30\n"))
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusAccepted {
		t.Fatalf("async upload failed: %v %v", err, res)
	}
	var upJob struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	_ = json.NewDecoder(res.Body).Decode(&upJob)
	_ = res.Body.Close()
	if upJob.ID == "" {
		t.Fatalf("empty async upload job id")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := doJSON(http.MethodGet, "/api/v1/files/uploads/"+upJob.ID, "")
		_ = json.NewDecoder(r.Body).Decode(&upJob)
		_ = r.Body.Close()
		if upJob.State == "done" {
			break
		}
		if upJob.State == "error" {
			t.Fatalf("async upload job failed")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if upJob.State != "done" {
		t.Fatalf("async upload did not finish: state=%s", upJob.State)
	}

	// Download uploaded file
	res = doJSON(http.MethodGet, "/api/v1/files/download?path=/sd/gcodes/async_test.nc", "")
	bodyBytes, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(bodyBytes), "G0 X1 Y2") {
		t.Fatalf("download failed: status=%d body=%q", res.StatusCode, string(bodyBytes))
	}

	// Job resume
	res = doJSON(http.MethodPost, "/api/v1/job/resume", "")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST /job/resume = %d", res.StatusCode)
	}

	// Override
	res = doJSON(http.MethodPost, "/api/v1/control/override", `{"target":"feed","percent":120}`)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST /control/override = %d", res.StatusCode)
	}

	// Settings GET + PATCH
	res = doJSON(http.MethodGet, "/api/v1/settings", "")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings = %d", res.StatusCode)
	}
	res = doJSON(http.MethodPatch, "/api/v1/settings", `{"pollIdleMs":1500,"logLevel":"debug"}`)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /settings = %d", res.StatusCode)
	}

	// Logs GET
	res = doJSON(http.MethodGet, "/api/v1/logs?limit=25", "")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /logs = %d", res.StatusCode)
	}

	// MDI valid & blocked
	res = doJSON(http.MethodPost, "/api/v1/mdi", `{"command":"version"}`)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST /mdi version = %d", res.StatusCode)
	}
	res = doJSON(http.MethodPost, "/api/v1/mdi", `{"command":"config-set foo bar"}`)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /mdi config-set = %d, want 403", res.StatusCode)
	}

	// Mkdir (mock may return 400 or 200; verify handler executes & rejects invalid JSON)
	res = doJSON(http.MethodPost, "/api/v1/files/mkdir", `{invalid`)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /files/mkdir bad json = %d, want 400", res.StatusCode)
	}
}
