package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/slaesh/carvera-bridge/internal/api"
	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/mock"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

func TestSecurityGuardsContentTypeCORSAndUploadLimit(t *testing.T) {
	const token = "test-secret"
	_, _, hs := setupTestBridge(t, token)

	// Default config emits NO wildcard CORS header.
	res, err := http.Get(hs.URL + "/health")
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	_ = res.Body.Close()
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO by default, got %q", got)
	}

	// CSRF guard: text/plain POST to /api/v1/mdi must fail with 415.
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/v1/mdi", strings.NewReader(`{"command":"version"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "text/plain")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("mdi text/plain: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain, got %d", res.StatusCode)
	}

	// Upload exceeding MaxUploadBytes must return 413 instead of truncating silently.
	tooBig := bytes.NewReader(make([]byte, api.MaxUploadBytes+1))
	req, _ = http.NewRequest(http.MethodPost, hs.URL+"/api/v1/files/upload?name=huge.nc", tooBig)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("oversized upload: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized upload, got %d", res.StatusCode)
	}

	// Unknown async upload job returns 404.
	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/api/v1/files/uploads/does-not-exist", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get unknown upload: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown upload job, got %d", res.StatusCode)
	}

	// SSE rejects unauthenticated requests when a token is configured.
	res, err = http.Get(hs.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("sse unauth: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated SSE, got %d", res.StatusCode)
	}

	// SSE accepts ?token= and streams text/event-stream.
	ctx, cancel := context.WithCancel(context.Background())
	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+"/api/v1/events?token="+token, nil)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("sse auth: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		cancel()
		t.Fatalf("expected 200 for authenticated SSE, got %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		_ = res.Body.Close()
		cancel()
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	cancel()
	_ = res.Body.Close()
}

func TestExplicitAllowOriginHeader(t *testing.T) {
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

	srv := api.NewServer(mgr, api.Config{
		Token:       "tok",
		AllowOrigin: "https://example.local, http://localhost:5173",
	})
	hs := httptest.NewServer(srv)
	defer hs.Close()

	// Matching origin is echoed with Vary: Origin.
	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/health", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	_ = res.Body.Close()
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("expected explicit ACAO header, got %q", got)
	}
	if got := res.Header.Get("Vary"); got != "Origin" {
		t.Fatalf("expected Vary: Origin, got %q", got)
	}

	// Non-matching origin receives no ACAO header.
	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("health evil origin: %v", err)
	}
	_ = res.Body.Close()
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO for untrusted origin, got %q", got)
	}
}
