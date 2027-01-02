package machine

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	BackupStatusPending   = "pending"
	BackupStatusRunning   = "running"
	BackupStatusCompleted = "completed"
	BackupStatusFailed    = "failed"

	maxStoredBackupJobs = 20
)

var (
	ErrBackupNotFound   = errors.New("backup job not found")
	ErrBackupIncomplete = errors.New("backup job is not completed yet")
)

type BackupJobRecord struct {
	ID          string
	Status      string
	StartedAt   time.Time
	FinishedAt  *time.Time
	CurrentFile string
	FilesDone   int
	FilesTotal  int
	Filename    string
	SizeBytes   int64
	SHA256      string
	Error       string

	filePath string
	data     []byte
}

func (r *BackupJobRecord) clone() BackupJobRecord {
	cp := *r
	if r.FinishedAt != nil {
		t := *r.FinishedAt
		cp.FinishedAt = &t
	}
	cp.data = nil
	return cp
}

// BackupStore manages asynchronous read-only Carvera backup jobs.
// If dir is non-empty and writable, ZIP archives are persisted under dir/<id>.zip;
// otherwise the store gracefully falls back to keeping completed archives in memory.
type BackupStore struct {
	mu      sync.Mutex
	dir     string
	jobs    map[string]*BackupJobRecord
	order   []string
	running bool
}

func NewBackupStore(dir string) *BackupStore {
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("backup store: cannot create dir %q (%v); using in-memory fallback", dir, err)
			dir = ""
		}
	}
	return &BackupStore{
		dir:  dir,
		jobs: make(map[string]*BackupJobRecord),
	}
}

func newBackupID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("bkp-%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

// Start creates and starts an asynchronous backup job using mgr.
func (s *BackupStore) Start(mgr *Manager) (BackupJobRecord, error) {
	initial, err := s.createJob(mgr)
	if err != nil {
		return BackupJobRecord{}, err
	}
	go s.run(mgr, initial.ID)
	return initial, nil
}

// RunSync creates and runs a backup job synchronously, recording it in the store.
func (s *BackupStore) RunSync(mgr *Manager) (BackupJobRecord, error) {
	initial, err := s.createJob(mgr)
	if err != nil {
		return BackupJobRecord{}, err
	}
	s.run(mgr, initial.ID)
	final, _ := s.Get(initial.ID)
	if final.Status == BackupStatusFailed {
		return final, errors.New(final.Error)
	}
	return final, nil
}

func (s *BackupStore) createJob(mgr *Manager) (BackupJobRecord, error) {
	if err := mgr.checkWritable(); err != nil {
		return BackupJobRecord{}, err
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return BackupJobRecord{}, ErrBusyXfer
	}
	id := newBackupID()
	rec := &BackupJobRecord{
		ID:        id,
		Status:    BackupStatusPending,
		StartedAt: time.Now().UTC(),
		Filename:  fmt.Sprintf("carvera-backup-%s.zip", time.Now().Format("2006-01-02_150405")),
	}
	s.jobs[id] = rec
	s.order = append([]string{id}, s.order...)
	s.running = true
	s.pruneLocked()
	initial := rec.clone()
	s.mu.Unlock()
	return initial, nil
}

func (s *BackupStore) run(mgr *Manager, id string) {
	s.mu.Lock()
	if rec, ok := s.jobs[id]; ok {
		rec.Status = BackupStatusRunning
	}
	s.mu.Unlock()

	zipData, err := mgr.CreateBackupZipWithProgress(func(file string, done, total int) {
		s.mu.Lock()
		if rec, ok := s.jobs[id]; ok {
			rec.CurrentFile = file
			rec.FilesDone = done
			rec.FilesTotal = total
		}
		s.mu.Unlock()
	})

	finished := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false

	rec, ok := s.jobs[id]
	if !ok {
		return
	}
	rec.FinishedAt = &finished
	rec.CurrentFile = ""
	if err != nil {
		rec.Status = BackupStatusFailed
		rec.Error = err.Error()
		log.Printf("backup job %s failed: %v", id, err)
		return
	}

	sum := sha256.Sum256(zipData)
	rec.SHA256 = hex.EncodeToString(sum[:])
	rec.SizeBytes = int64(len(zipData))

	if s.dir != "" {
		p := filepath.Join(s.dir, id+".zip")
		if writeErr := os.WriteFile(p, zipData, 0o600); writeErr != nil {
			log.Printf("backup job %s: failed to write %q (%v); keeping in memory", id, p, writeErr)
			rec.data = zipData
		} else {
			rec.filePath = p
		}
	} else {
		rec.data = zipData
	}

	rec.Status = BackupStatusCompleted
	log.Printf("backup job %s completed (%d bytes, sha256=%s)", id, rec.SizeBytes, rec.SHA256[:12])
}

func (s *BackupStore) List() []BackupJobRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]BackupJobRecord, 0, len(s.order))
	for _, id := range s.order {
		if rec, ok := s.jobs[id]; ok {
			out = append(out, rec.clone())
		}
	}
	return out
}

func (s *BackupStore) Get(id string) (BackupJobRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.jobs[id]
	if !ok {
		return BackupJobRecord{}, false
	}
	return rec.clone(), true
}

func (s *BackupStore) ReadZIP(id string) (BackupJobRecord, []byte, error) {
	s.mu.Lock()
	rec, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return BackupJobRecord{}, nil, ErrBackupNotFound
	}
	if rec.Status != BackupStatusCompleted {
		s.mu.Unlock()
		return rec.clone(), nil, ErrBackupIncomplete
	}
	meta := rec.clone()
	filePath := rec.filePath
	memData := rec.data
	s.mu.Unlock()

	if filePath != "" {
		data, err := os.ReadFile(filePath)
		if err != nil {
			return meta, nil, err
		}
		return meta, data, nil
	}
	return meta, memData, nil
}

func (s *BackupStore) pruneLocked() {
	for len(s.order) > maxStoredBackupJobs {
		lastID := s.order[len(s.order)-1]
		s.order = s.order[:len(s.order)-1]
		if old, ok := s.jobs[lastID]; ok {
			if old.filePath != "" {
				_ = os.Remove(old.filePath)
			}
			delete(s.jobs, lastID)
		}
	}
}
