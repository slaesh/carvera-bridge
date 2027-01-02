package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/slaesh/carvera-bridge/internal/api/generated"
	"github.com/slaesh/carvera-bridge/internal/machine"
	"github.com/slaesh/carvera-bridge/internal/xmodem"
)

// BridgeVersion is the reported API version; override at build time via:
// -ldflags "-X github.com/slaesh/carvera-bridge/internal/api.BridgeVersion=x.y.z"
var BridgeVersion = "0.2.0"

// MaxUploadBytes is the maximum accepted size for G-code uploads (32 MiB).
const MaxUploadBytes = 32 << 20

type Config struct {
	Token        string
	Name         string
	RelayEnabled bool
	RelayClients func() int
	AllowOrigin  string
	BackupDir    string
}

type Server struct {
	mgr             *machine.Manager
	cfg             Config
	backups         *machine.BackupStore
	firmwareUpdates *machine.FirmwareUpdateStore
	uploads         *uploadManager
	mux             *http.ServeMux
}

func NewServer(mgr *machine.Manager, cfg Config) *Server {
	if cfg.Name == "" {
		cfg.Name = "Carvera Bridge"
	}
	if cfg.BackupDir == "" {
		cfg.BackupDir = "/tmp/carvera-backups"
	}
	s := &Server{
		mgr:             mgr,
		cfg:             cfg,
		backups:         machine.NewBackupStore(cfg.BackupDir),
		firmwareUpdates: machine.NewFirmwareUpdateStore(),
		uploads:         newUploadManager(),
		mux:             http.NewServeMux(),
	}
	s.routes()
	return s
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) matchAllowOrigin(origin string) string {
	cfg := strings.TrimSpace(s.cfg.AllowOrigin)
	if cfg == "" {
		return ""
	}
	if cfg == "*" {
		return "*"
	}
	if origin == "" {
		return ""
	}
	for _, entry := range strings.Split(cfg, ",") {
		if strings.TrimSpace(entry) == origin {
			return origin
		}
	}
	return ""
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if allow := s.matchAllowOrigin(r.Header.Get("Origin")); allow != "" {
		w.Header().Set("Access-Control-Allow-Origin", allow)
		if allow != "*" {
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	start := time.Now()
	s.mux.ServeHTTP(rec, r)
	log.Printf("http %s %s -> %d (%s)", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/info", s.handleInfo)
	s.mux.HandleFunc("GET /api/v1/status", s.handleStatus)
	s.mux.HandleFunc("GET /api/v1/anchors", s.handleGetAnchors)
	s.mux.HandleFunc("GET /api/v1/config", s.withAuth(s.handleGetFirmwareConfig))
	s.mux.HandleFunc("PATCH /api/v1/config", s.withAuth(s.handleUpdateFirmwareConfig))
	s.mux.HandleFunc("GET /api/v1/files", s.handleListFiles)
	s.mux.HandleFunc("DELETE /api/v1/files", s.withAuth(s.handleDeleteFile))
	s.mux.HandleFunc("POST /api/v1/files/mkdir", s.withAuth(s.handleMakeDir))
	s.mux.HandleFunc("POST /api/v1/files/upload", s.withAuth(s.handleUpload))
	s.mux.HandleFunc("GET /api/v1/files/uploads/{id}", s.withAuth(s.handleGetUpload))
	s.mux.HandleFunc("GET /api/v1/files/download", s.withAuth(s.handleDownload))
	s.mux.HandleFunc("POST /api/v1/backup", s.withAuth(s.handleBackup))
	s.mux.HandleFunc("GET /api/v1/backups", s.withAuth(s.handleListBackups))
	s.mux.HandleFunc("GET /api/v1/backups/{id}", s.withAuth(s.handleGetBackup))
	s.mux.HandleFunc("GET /api/v1/backups/{id}/download", s.withAuth(s.handleDownloadBackup))
	s.mux.HandleFunc("POST /api/v1/firmware/update", s.withAuth(s.handleUpdateFirmware))
	s.mux.HandleFunc("GET /api/v1/firmware/updates", s.withAuth(s.handleListFirmwareUpdates))
	s.mux.HandleFunc("GET /api/v1/firmware/updates/{id}", s.withAuth(s.handleGetFirmwareUpdate))
	s.mux.HandleFunc("POST /api/v1/job/play", s.withAuth(s.handlePlay))
	s.mux.HandleFunc("POST /api/v1/job/pause", s.withAuth(s.handlePause))
	s.mux.HandleFunc("POST /api/v1/job/resume", s.withAuth(s.handleResume))
	s.mux.HandleFunc("POST /api/v1/job/abort", s.withAuth(s.handleAbort))
	s.mux.HandleFunc("POST /api/v1/control/override", s.withAuth(s.handleOverride))
	s.mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	s.mux.HandleFunc("PATCH /api/v1/settings", s.withAuth(s.handleUpdateSettings))
	s.mux.HandleFunc("GET /api/v1/logs", s.handleGetLogs)
	s.mux.HandleFunc("POST /api/v1/mdi", s.withAuth(s.handleMDI))
	s.mux.HandleFunc("GET /api/v1/events", s.handleSSE)
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Token != "" {
			auth := r.Header.Get("Authorization")
			want := "Bearer " + s.cfg.Token
			if subtle.ConstantTimeCompare([]byte(auth), []byte(want)) != 1 {
				writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	snap := s.mgr.Snapshot()
	writeJSON(w, http.StatusOK, generated.HealthResponse{
		Ok:        true,
		Connected: snap.Connected,
		Owner:     generated.SessionOwner(snap.Owner),
		Protocol:  generated.WireProtocol(snap.Protocol),
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	snap := s.mgr.Snapshot()
	clients := 0
	if s.cfg.RelayClients != nil {
		clients = s.cfg.RelayClients()
	}
	var fw *string
	if snap.FirmwareVersion != "" {
		v := snap.FirmwareVersion
		fw = &v
	}
	writeJSON(w, http.StatusOK, generated.InfoResponse{
		Name:            s.cfg.Name,
		Version:         BridgeVersion,
		FirmwareVersion: fw,
		Connected:       snap.Connected,
		Transport:       s.mgr.TransportAddress(),
		Protocol:        generated.WireProtocol(snap.Protocol),
		Owner:           generated.SessionOwner(snap.Owner),
		RelayEnabled:    s.cfg.RelayEnabled,
		RelayClients:    clients,
	})
}

func (s *Server) handleGetAnchors(w http.ResponseWriter, _ *http.Request) {
	anchors, err := s.mgr.GetAnchors()
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.AnchorsResponse{
		Anchor1: generated.AnchorPoint{
			X: anchors.Anchor1.X,
			Y: anchors.Anchor1.Y,
		},
		Anchor2: generated.AnchorPoint{
			X: anchors.Anchor2.X,
			Y: anchors.Anchor2.Y,
		},
		Anchor2Offset: generated.AnchorPoint{
			X: anchors.Anchor2Offset.X,
			Y: anchors.Anchor2Offset.Y,
		},
		LaserOffset: &generated.AnchorPoint3D{
			X: anchors.LaserOffset.X,
			Y: anchors.LaserOffset.Y,
			Z: anchors.LaserOffset.Z,
		},
	})
}

func (s *Server) handleGetFirmwareConfig(w http.ResponseWriter, _ *http.Request) {
	entries, err := s.mgr.GetFirmwareConfig()
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.FirmwareConfigResponse{
		Entries: entries,
	})
}

func (s *Server) handleUpdateFirmwareConfig(w http.ResponseWriter, r *http.Request) {
	var req generated.FirmwareConfigPatchRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	updated, err := s.mgr.SetFirmwareConfig(req.Values)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	entries, err := s.mgr.GetFirmwareConfig()
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.FirmwareConfigResponse{
		Entries: entries,
		Updated: &updated,
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	snap := s.mgr.Snapshot()
	ts := snap.UpdatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	payload := map[string]any{
		"type":      "status",
		"ts":        ts.Format(time.RFC3339Nano),
		"connected": snap.Connected,
		"protocol":  snap.Protocol,
		"owner":     snap.Owner,
	}
	if snap.Status != nil {
		payload["machine"] = snap.Status
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("dir")
	entries, cleanDir, err := s.mgr.ListFiles(dir)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	out := make([]generated.FileEntry, 0, len(entries))
	for _, e := range entries {
		var mod *string
		if e.Modified != "" {
			m := e.Modified
			mod = &m
		}
		out = append(out, generated.FileEntry{
			Name:     e.Name,
			Path:     e.Path,
			IsDir:    e.IsDir,
			Size:     e.Size,
			Modified: mod,
		})
	}
	writeJSON(w, http.StatusOK, generated.FileListResponse{
		Dir:     cleanDir,
		Entries: out,
	})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "query parameter 'name' is required")
		return
	}
	skip := r.URL.Query().Get("skipIfSame") != "false"
	isAsync := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("async")), "true") ||
		strings.TrimSpace(r.URL.Query().Get("async")) == "1"
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxUploadBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", fmt.Sprintf("upload exceeds %d bytes limit", MaxUploadBytes))
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if isAsync {
		target := "/sd/gcodes/" + strings.TrimLeft(name, "/")
		job := s.uploads.Create(target, int64(len(data)))
		go func(jobID string, fileName string, payload []byte, skipSame bool) {
			s.uploads.Update(jobID, func(j *generated.UploadJob) {
				j.State = generated.UploadJobStatusRunning
			})
			p, md5Hex, skipped, durMs, upErr := s.mgr.UploadGcodeWithProgress(
				fileName,
				payload,
				skipSame,
				func(sent, total int) {
					pct := 0
					if total > 0 {
						pct = (sent * 100) / total
						if pct > 100 {
							pct = 100
						}
					}
					s.uploads.Update(jobID, func(j *generated.UploadJob) {
						j.SentBytes = int64(sent)
						j.ProgressPct = pct
					})
				},
			)
			if upErr != nil {
				msg := upErr.Error()
				s.uploads.Update(jobID, func(j *generated.UploadJob) {
					j.State = generated.UploadJobStatusError
					j.Error = &msg
				})
				return
			}
			md5Copy := md5Hex
			s.uploads.Update(jobID, func(j *generated.UploadJob) {
				j.State = generated.UploadJobStatusDone
				j.Path = p
				j.Md5 = &md5Copy
				j.Skipped = skipped
				j.DurationMs = durMs
				j.SentBytes = int64(len(payload))
				j.ProgressPct = 100
			})
		}(job.Id, name, data, skip)
		writeJSON(w, http.StatusAccepted, job)
		return
	}
	p, md5Hex, skipped, durMs, err := s.mgr.UploadGcode(name, data, skip)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.UploadResponse{
		Path:       p,
		Bytes:      int64(len(data)),
		Md5:        md5Hex,
		Skipped:    skipped,
		DurationMs: durMs,
	})
}

func (s *Server) handleGetUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.uploads.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "upload job not found")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	ifMatchMD5 := strings.TrimSpace(r.URL.Query().Get("ifMatchMd5"))
	data, md5Hex, err := s.mgr.DownloadFileIfModified(rawPath, ifMatchMD5)
	if err != nil {
		if errors.Is(err, xmodem.ErrNotModified) {
			if md5Hex != "" {
				w.Header().Set("ETag", `"`+md5Hex+`"`)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		writeDomainError(w, err)
		return
	}
	if md5Hex != "" {
		w.Header().Set("ETag", `"`+md5Hex+`"`)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleDeleteFile(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Query().Get("path")
	recursive := r.URL.Query().Get("recursive") == "true" || r.URL.Query().Get("recursive") == "1"
	if err := s.mgr.DeleteGcodeRecursive(rawPath, recursive); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true})
}

func (s *Server) handleMakeDir(w http.ResponseWriter, r *http.Request) {
	var body generated.MakeDirJSONBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if err := s.mgr.MakeDir(body.Path); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true})
}

func toBackupJobDTO(r machine.BackupJobRecord) generated.BackupJob {
	job := generated.BackupJob{
		Id:         r.ID,
		Status:     generated.BackupJobStatus(r.Status),
		StartedAt:  r.StartedAt,
		FinishedAt: r.FinishedAt,
		FilesDone:  r.FilesDone,
		FilesTotal: r.FilesTotal,
	}
	if r.CurrentFile != "" {
		v := r.CurrentFile
		job.CurrentFile = &v
	}
	if r.Filename != "" {
		v := r.Filename
		job.Filename = &v
	}
	if r.SizeBytes > 0 {
		v := r.SizeBytes
		job.SizeBytes = &v
	}
	if r.SHA256 != "" {
		v := r.SHA256
		job.Sha256 = &v
	}
	if r.Error != "" {
		v := r.Error
		job.Error = &v
	}
	return job
}

func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	// Default is asynchronous (202 Accepted). Pass ?async=false for legacy synchronous ZIP streaming.
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("async")), "false") {
		zipData, err := s.mgr.CreateBackupZip()
		if err != nil {
			writeDomainError(w, err)
			return
		}
		name := fmt.Sprintf("carvera-backup-%s.zip", time.Now().Format("2006-01-02_150405"))
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipData)
		return
	}

	rec, err := s.backups.Start(s.mgr)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, toBackupJobDTO(rec))
}

func (s *Server) handleListBackups(w http.ResponseWriter, _ *http.Request) {
	recs := s.backups.List()
	jobs := make([]generated.BackupJob, 0, len(recs))
	for _, r := range recs {
		jobs = append(jobs, toBackupJobDTO(r))
	}
	writeJSON(w, http.StatusOK, generated.BackupListResponse{Jobs: jobs})
}

func (s *Server) handleGetBackup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.backups.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "backup job not found")
		return
	}
	writeJSON(w, http.StatusOK, toBackupJobDTO(rec))
}

func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	meta, zipData, err := s.backups.ReadZIP(id)
	if err != nil {
		switch {
		case errors.Is(err, machine.ErrBackupNotFound):
			writeError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, machine.ErrBackupIncomplete):
			writeError(w, http.StatusConflict, "conflict", err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
		}
		return
	}
	name := meta.Filename
	if name == "" {
		name = id + ".zip"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipData)
}

func toFirmwareUpdateJobDTO(r machine.FirmwareUpdateRecord) generated.FirmwareUpdateJob {
	job := generated.FirmwareUpdateJob{
		Id:          r.ID,
		Status:      generated.FirmwareUpdateStatus(r.Status),
		Phase:       generated.FirmwareUpdatePhase(r.Phase),
		StartedAt:   r.StartedAt,
		FinishedAt:  r.FinishedAt,
		SizeBytes:   r.SizeBytes,
		Verified:    r.Verified,
		ProgressPct: r.ProgressPct,
	}
	if r.MD5 != "" {
		v := r.MD5
		job.Md5 = &v
	}
	if r.SHA256 != "" {
		v := r.SHA256
		job.Sha256 = &v
	}
	if r.BackupJobID != "" {
		v := r.BackupJobID
		job.BackupJobId = &v
	}
	if r.PreviousVersion != "" {
		v := r.PreviousVersion
		job.PreviousVersion = &v
	}
	if r.NewVersion != "" {
		v := r.NewVersion
		job.NewVersion = &v
	}
	if r.Error != "" {
		v := r.Error
		job.Error = &v
	}
	return job
}

func parseBoolQueryDefault(r *http.Request, key string, def bool) (bool, error) {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	switch raw {
	case "":
		return def, nil
	case "true", "1", "yes":
		return true, nil
	case "false", "0", "no":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean value %q for query parameter %q", raw, key)
	}
}

func (s *Server) handleUpdateFirmware(w http.ResponseWriter, r *http.Request) {
	confirm, err := parseBoolQueryDefault(r, "confirm", false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if s.mgr.SafeMode() && !confirm {
		writeError(w, http.StatusForbidden, "forbidden", "safe mode is enabled; pass ?confirm=true to update firmware")
		return
	}

	isAsync, err := parseBoolQueryDefault(r, "async", true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	doBackup, err := parseBoolQueryDefault(r, "backup", true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	doReset, err := parseBoolQueryDefault(r, "reset", true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	opts := machine.FirmwareUpdateOptions{
		Backup:         doBackup,
		Reset:          doReset,
		ExpectedMD5:    strings.TrimSpace(r.URL.Query().Get("expectedMd5")),
		ExpectedSHA256: strings.TrimSpace(r.URL.Query().Get("expectedSha256")),
	}

	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, machine.MaxFirmwareBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", fmt.Sprintf("firmware exceeds %d bytes limit", machine.MaxFirmwareBytes))
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	if isAsync {
		rec, err := s.firmwareUpdates.Start(s.mgr, s.backups, data, opts)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, toFirmwareUpdateJobDTO(rec))
		return
	}

	rec, err := s.firmwareUpdates.RunSync(s.mgr, s.backups, data, opts)
	if err != nil {
		if rec.ID != "" {
			writeError(w, http.StatusInternalServerError, "firmware_update_failed", fmt.Sprintf("%s (job=%s)", err.Error(), rec.ID))
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toFirmwareUpdateJobDTO(rec))
}

func (s *Server) handleListFirmwareUpdates(w http.ResponseWriter, _ *http.Request) {
	recs := s.firmwareUpdates.List()
	jobs := make([]generated.FirmwareUpdateJob, 0, len(recs))
	for _, r := range recs {
		jobs = append(jobs, toFirmwareUpdateJobDTO(r))
	}
	writeJSON(w, http.StatusOK, generated.FirmwareUpdateListResponse{Jobs: jobs})
}

func (s *Server) handleGetFirmwareUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, ok := s.firmwareUpdates.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "firmware update job not found")
		return
	}
	writeJSON(w, http.StatusOK, toFirmwareUpdateJobDTO(rec))
}

func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	var req generated.PlayJobRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ocodes := req.Ocodes != nil && *req.Ocodes
	if err := s.mgr.PlayJob(req.Path, ocodes); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true})
}

func (s *Server) handlePause(w http.ResponseWriter, _ *http.Request) {
	if err := s.mgr.SendRealtime('!'); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true})
}

func (s *Server) handleResume(w http.ResponseWriter, _ *http.Request) {
	if err := s.mgr.SendRealtime('~'); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true})
}

func (s *Server) handleAbort(w http.ResponseWriter, _ *http.Request) {
	if err := s.mgr.Abort(); err != nil {
		writeDomainError(w, err)
		return
	}
	msg := "abort sent (0x18)"
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true, Message: &msg})
}

func (s *Server) handleOverride(w http.ResponseWriter, r *http.Request) {
	var req generated.OverrideRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if err := s.mgr.SetOverride(string(req.Target), req.Percent); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, generated.OkResponse{Ok: true})
}

func toSettingsDTO(st machine.RuntimeSettings) generated.BridgeRuntimeSettings {
	return generated.BridgeRuntimeSettings{
		PollRunMs:              st.PollRunMs,
		PollIdleMs:             st.PollIdleMs,
		PollAlarmMs:            st.PollAlarmMs,
		ConnectFlushEnabled:    st.ConnectFlushEnabled,
		ConnectFlushCount:      st.ConnectFlushCount,
		ParserStatePollEnabled: st.ParserStatePollEnabled,
		ParserStatePollEveryN:  st.ParserStatePollEveryN,
		LogLevel:               generated.BridgeLogLevel(st.LogLevel),
	}
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, toSettingsDTO(s.mgr.Settings()))
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var dto generated.BridgeRuntimeSettingsPatch
	if !decodeJSONBody(w, r, &dto) {
		return
	}
	var logLevel *string
	if dto.LogLevel != nil {
		lvl := string(*dto.LogLevel)
		logLevel = &lvl
	}
	patch := machine.RuntimeSettingsPatch{
		PollRunMs:              dto.PollRunMs,
		PollIdleMs:             dto.PollIdleMs,
		PollAlarmMs:            dto.PollAlarmMs,
		ConnectFlushEnabled:    dto.ConnectFlushEnabled,
		ConnectFlushCount:      dto.ConnectFlushCount,
		ParserStatePollEnabled: dto.ParserStatePollEnabled,
		ParserStatePollEveryN:  dto.ParserStatePollEveryN,
		LogLevel:               logLevel,
	}
	next, err := s.mgr.UpdateSettings(patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, toSettingsDTO(next))
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	level, lines := s.mgr.Logs(limit)
	writeJSON(w, http.StatusOK, generated.LogListResponse{
		Level: generated.BridgeLogLevel(level),
		Lines: lines,
	})
}

func (s *Server) handleMDI(w http.ResponseWriter, r *http.Request) {
	var req generated.MdiRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	lines, err := s.mgr.SendMDI(req.Command)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if lines == nil {
		lines = []string{}
	}
	writeJSON(w, http.StatusOK, generated.MdiResponse{
		Command: req.Command,
		Lines:   lines,
	})
}

// handleSSE streams live status snapshots over Server-Sent Events (zero dependencies).
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Token != "" {
		want := "Bearer " + s.cfg.Token
		auth := r.Header.Get("Authorization")
		qToken := r.URL.Query().Get("token")
		headerOK := subtle.ConstantTimeCompare([]byte(auth), []byte(want)) == 1
		queryOK := qToken != "" && subtle.ConstantTimeCompare([]byte(qToken), []byte(s.cfg.Token)) == 1
		if !headerOK && !queryOK {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			return
		}
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "no_flusher", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		snap := s.mgr.Snapshot()
		payload := map[string]any{
			"type":      "status",
			"ts":        time.Now().UTC().Format(time.RFC3339Nano),
			"connected": snap.Connected,
			"protocol":  snap.Protocol,
			"owner":     snap.Owner,
		}
		if snap.Status != nil {
			payload["machine"] = snap.Status
		}
		b, _ := json.Marshal(payload)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()

		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	log.Printf("http error %d (%s): %s", status, code, msg)
	writeJSON(w, status, generated.ErrorEnvelope{
		Code:  code,
		Error: msg,
	})
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, machine.ErrForbiddenPath), errors.Is(err, machine.ErrForbiddenMDI):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, machine.ErrMachineInHold):
		writeError(w, http.StatusConflict, "machine_in_hold", err.Error())
	case errors.Is(err, machine.ErrBusyRelay), errors.Is(err, machine.ErrBusyXfer), errors.Is(err, machine.ErrFirmwareNotIdle):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, machine.ErrNotConn):
		writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	}
}
