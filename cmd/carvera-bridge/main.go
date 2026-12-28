package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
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

func main() {
	transportAddr := flag.String("transport", envOr("CARVERA_TRANSPORT", ""), "tcp://host:port or serial:///dev/ttyCarvera?baud=115200 (auto-discovers UDP 3333 if empty)")
	serialTargetBaudStr := envOr("CARVERA_SERIAL_TARGET_BAUD", strconv.Itoa(transport.DefaultHighSpeedSerialBaud))
	serialTargetBaudDefault, err := strconv.Atoi(serialTargetBaudStr)
	if err != nil || serialTargetBaudDefault < 0 {
		serialTargetBaudDefault = transport.DefaultHighSpeedSerialBaud
	}
	serialTargetBaud := flag.Int("serial-target-baud", serialTargetBaudDefault, "Optional runtime USB serial baud upgrade target for Community Firmware >= 2.1.0 (0 to disable)")
	listenAddr := flag.String("listen", envOr("CARVERA_LISTEN", ":8080"), "HTTP API listen address")
	token := flag.String("token", envOr("CARVERA_TOKEN", ""), "Bearer token for mutating API endpoints")
	relayAddr := flag.String("relay", envOr("CARVERA_RELAY", ""), "Optional TCP relay address (e.g. :2222)")
	advertiseIP := flag.String("advertise-ip", envOr("CARVERA_ADVERTISE_IP", ""), "IP announced on UDP 3333 beacon")
	beaconName := flag.String("name", envOr("CARVERA_NAME", "Carvera_Bridge"), "Machine name announced on UDP beacon")
	safeMode := flag.Bool("safe-mode", envOr("CARVERA_SAFE_MODE", "true") != "false", "Block destructive MDI commands")
	backupDir := flag.String("backup-dir", envOr("CARVERA_BACKUP_DIR", "/tmp/carvera-backups"), "Directory for storing async backup ZIP archives")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := *transportAddr
	if addr == "" {
		log.Println("auto-discovering Carvera on UDP 3333 ...")
		name, ip, port, err := transport.DiscoverUDP(ctx, 10*time.Second)
		if err != nil {
			log.Fatalf("discovery failed (pass --transport tcp://ip:2222): %v", err)
		}
		addr = fmt.Sprintf("tcp://%s:%d", ip, port)
		log.Printf("discovered %s at %s", name, addr)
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
	if *serialTargetBaud > 0 {
		mgr.SetTargetBaud(*serialTargetBaud)
	}
	if err := mgr.Connect(ctx); err != nil {
		log.Printf("warning: initial connect failed (%v); will retry in background", err)
	} else {
		log.Printf("connected to %s (fw=%s)", mgr.TransportAddress(), mgr.Snapshot().FirmwareVersion)
	}

	// Background poll & reconnect loop
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !mgr.Snapshot().Connected {
					_ = mgr.Connect(ctx)
					continue
				}
				_ = mgr.PollStatus()
			}
		}
	}()

	var relaySrv *relay.Server
	if *relayAddr != "" {
		udpPort := 0
		if *advertiseIP != "" {
			udpPort = 3333
		}
		relaySrv = relay.NewServer(mgr, *relayAddr, *beaconName, *advertiseIP, udpPort)
		go func() {
			log.Printf("TCP controller relay listening on %s", *relayAddr)
			if err := relaySrv.Run(ctx); err != nil {
				log.Printf("relay error: %v", err)
			}
		}()
	}

	apiSrv := api.NewServer(mgr, api.Config{
		Token:        *token,
		Name:         *beaconName,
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
