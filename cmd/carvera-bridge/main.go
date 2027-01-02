package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/slaesh/carvera-bridge/internal/api"
	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/relay"
	"github.com/slaesh/carvera-bridge/internal/transport"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func main() {
	transportAddr := flag.String("transport", envOr("CARVERA_TRANSPORT", ""), "tcp://host:port or serial:///dev/ttyCarvera?baud=115200 (auto-discovers UDP 3333 if empty)")
	serialTargetBaudStr := envOr("CARVERA_SERIAL_TARGET_BAUD", strconv.Itoa(transport.DefaultHighSpeedSerialBaud))
	serialTargetBaudDefault, err := strconv.Atoi(serialTargetBaudStr)
	if err != nil || serialTargetBaudDefault < 0 {
		serialTargetBaudDefault = transport.DefaultHighSpeedSerialBaud
	}
	serialTargetBaud := flag.Int("serial-target-baud", serialTargetBaudDefault, "Optional runtime USB serial baud upgrade target for Community Firmware >= 2.1.0 (0 to disable)")
	listenAddr := flag.String("listen", envOr("CARVERA_LISTEN", ":8080"), "HTTP API listen address")
	token := flag.String("token", envOr("CARVERA_TOKEN", ""), "Bearer token for mutating API endpoints (required unless listening on loopback or -allow-insecure is set)")
	allowInsecure := flag.Bool("allow-insecure", envOr("CARVERA_ALLOW_INSECURE", "false") == "true", "Allow starting without a Bearer token on a non-loopback address (NOT recommended)")
	allowOrigin := flag.String("allow-origin", envOr("CARVERA_ALLOW_ORIGIN", ""), "Optional CORS Access-Control-Allow-Origin value (empty disables cross-origin headers)")
	relayAddr := flag.String("relay", envOr("CARVERA_RELAY", ""), "Optional TCP relay address (e.g. :2222)")
	relayMode := flag.String("relay-mode", envOr("CARVERA_RELAY_MODE", relay.ModeExclusive), "Relay mode: exclusive (default) or multiplex (opt-in)")
	relayMaxClients := flag.Int("relay-max-clients", envIntOr("CARVERA_RELAY_MAX_CLIENTS", relay.DefaultMaxClients), "Max concurrent TCP clients in multiplex relay mode")
	featuresSpec := flag.String("features", envOr("CARVERA_FEATURES", ""), "Optional feature flag overrides (e.g. +ls_hidden,-baud_upgrade)")
	advertiseIP := flag.String("advertise-ip", envOr("CARVERA_ADVERTISE_IP", ""), "IP announced on UDP 3333 beacon")
	beaconName := flag.String("name", envOr("CARVERA_NAME", "Carvera_Bridge"), "Machine name announced on UDP beacon")
	safeMode := flag.Bool("safe-mode", envOr("CARVERA_SAFE_MODE", "true") != "false", "Block destructive MDI commands")
	backupDir := flag.String("backup-dir", envOr("CARVERA_BACKUP_DIR", "/tmp/carvera-backups"), "Directory for storing async backup ZIP archives")
	settingsFile := flag.String("settings-file", envOr("CARVERA_SETTINGS_FILE", ""), "Optional JSON file for persisting runtime bridge settings")
	pollRunMs := flag.Int("poll-run-ms", envIntOr("CARVERA_POLL_RUN_MS", 250), "Status poll interval while running/jogging/homing (ms)")
	pollIdleMs := flag.Int("poll-idle-ms", envIntOr("CARVERA_POLL_IDLE_MS", 1000), "Status poll interval while idle (ms)")
	pollAlarmMs := flag.Int("poll-alarm-ms", envIntOr("CARVERA_POLL_ALARM_MS", 2000), "Status poll interval while alarm/hold/offline (ms)")
	connectFlush := flag.Bool("connect-flush", envOr("CARVERA_CONNECT_FLUSH", "true") != "false", "Flush stale bytes with echo on connect")
	parserStatePoll := flag.Bool("poll-parser-state", envOr("CARVERA_POLL_PARSER_STATE", "true") != "false", "Periodically poll $G modal parser state while idle")
	logLevel := flag.String("log-level", envOr("CARVERA_LOG_LEVEL", "info"), "Diagnostic log level (error, warn, info, debug)")
	flag.Parse()

	if *token == "" && !isLoopbackAddr(*listenAddr) && !*allowInsecure {
		log.Fatalf("refusing to listen on %s without CARVERA_TOKEN (set CARVERA_TOKEN, bind to 127.0.0.1:8080, or pass --allow-insecure)", *listenAddr)
	}
	if *token == "" {
		log.Printf("warning: running without Bearer token authentication (listen=%s)", *listenAddr)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := *transportAddr
	if addr == "" {
		log.Println("auto-discovering Carvera on UDP 3333 ...")
		for {
			name, ip, port, err := transport.DiscoverUDP(ctx, 10*time.Second)
			if err == nil {
				addr = fmt.Sprintf("tcp://%s:%d", ip, port)
				log.Printf("discovered %s at %s", name, addr)
				break
			}
			if ctx.Err() != nil {
				return
			}
			log.Printf("discovery timed out (%v); retrying in 5s (pass --transport tcp://ip:2222 or serial://... to skip)", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}

	var tr transport.Transport
	if transport.IsSerialAddr(addr) {
		st, err := transport.NewSerialTransport(addr)
		if err != nil {
			log.Fatalf("invalid serial transport: %v", err)
		}
		tr = st
	} else {
		tr = transport.NewTCPTransport(addr)
	}
	mgr := machine.NewManager(tr, *safeMode)
	defs := machine.DefaultRuntimeSettings()
	defs.PollRunMs = *pollRunMs
	defs.PollIdleMs = *pollIdleMs
	defs.PollAlarmMs = *pollAlarmMs
	defs.ConnectFlushEnabled = *connectFlush
	defs.ParserStatePollEnabled = *parserStatePoll
	defs.LogLevel = *logLevel
	mgr.SetSettingsStore(machine.NewSettingsStore(defs, *settingsFile))
	if *featuresSpec != "" {
		overrides, ferr := machine.ParseFeatureOverrides(*featuresSpec)
		if ferr != nil {
			log.Fatalf("invalid CARVERA_FEATURES: %v", ferr)
		}
		mgr.SetFeatureOverrides(overrides)
	}
	if *serialTargetBaud > 0 {
		mgr.SetTargetBaud(*serialTargetBaud)
	}
	if err := mgr.Connect(ctx); err != nil {
		log.Printf("warning: initial connect failed (%v); will retry in background", err)
	} else {
		log.Printf("connected to %s (fw=%s)", mgr.TransportAddress(), mgr.Snapshot().FirmwareVersion)
	}

	// Adaptive background poll & reconnect loop
	go func() {
		timer := time.NewTimer(mgr.NextPollInterval())
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if !mgr.Snapshot().Connected {
					_ = mgr.Connect(ctx)
				} else {
					_ = mgr.PollStatus()
				}
				timer.Reset(mgr.NextPollInterval())
			}
		}
	}()

	var relaySrv *relay.Server
	if *relayAddr != "" {
		mode := strings.ToLower(strings.TrimSpace(*relayMode))
		if mode != "" && mode != relay.ModeExclusive && mode != relay.ModeMultiplex {
			log.Fatalf("invalid CARVERA_RELAY_MODE %q: expected %q or %q", *relayMode, relay.ModeExclusive, relay.ModeMultiplex)
		}
		udpPort := 0
		if *advertiseIP != "" {
			udpPort = 3333
		}
		relaySrv = relay.NewServer(mgr, *relayAddr, *beaconName, *advertiseIP, udpPort)
		relaySrv.SetMode(mode, *relayMaxClients)
		go func() {
			if relaySrv.Mode() == relay.ModeMultiplex {
				log.Printf("TCP controller relay listening on %s (mode=%s, maxClients=%d)", *relayAddr, relaySrv.Mode(), relaySrv.MaxClients())
			} else {
				log.Printf("TCP controller relay listening on %s (mode=%s)", *relayAddr, relaySrv.Mode())
			}
			if err := relaySrv.Run(ctx); err != nil {
				log.Printf("relay error: %v", err)
			}
		}()
	}

	apiSrv := api.NewServer(mgr, api.Config{
		Token:        *token,
		Name:         *beaconName,
		AllowOrigin:  *allowOrigin,
		RelayEnabled: relaySrv != nil,
		BackupDir:    *backupDir,
		RelayClients: func() int {
			if relaySrv == nil {
				return 0
			}
			return relaySrv.ClientCount()
		},
	})

	httpSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           apiSrv,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		_ = mgr.Close()
	}()

	log.Printf("carvera-bridge %s listening on %s (safeMode=%v)", api.BridgeVersion, *listenAddr, *safeMode)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http server error: %v", err)
	}
}
