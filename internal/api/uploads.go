package api

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/slaesh/carvera-bridge/internal/api/generated"
)

const maxUploadJobs = 32

type uploadManager struct {
	mu    sync.Mutex
	seq   atomic.Uint64
	order []string
	jobs  map[string]*generated.UploadJob
}

func newUploadManager() *uploadManager {
	return &uploadManager{
		jobs: make(map[string]*generated.UploadJob),
	}
}

func (u *uploadManager) Create(path string, totalBytes int64) generated.UploadJob {
	id := fmt.Sprintf("up-%d", u.seq.Add(1))
	job := &generated.UploadJob{
		Id:    id,
		State: generated.UploadJobStatusQueued,
		Path:  path,
		Bytes: totalBytes,
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.jobs[id] = job
	u.order = append(u.order, id)
	if len(u.order) > maxUploadJobs {
		kept := u.order[:0]
		toDrop := len(u.order) - maxUploadJobs
		for _, old := range u.order {
			if toDrop > 0 {
				if j, ok := u.jobs[old]; ok && (j.State == generated.UploadJobStatusDone || j.State == generated.UploadJobStatusError) {
					delete(u.jobs, old)
					toDrop--
					continue
				}
			}
			kept = append(kept, old)
		}
		u.order = kept
	}
	return *job
}

func (u *uploadManager) Get(id string) (generated.UploadJob, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	j, ok := u.jobs[id]
	if !ok {
		return generated.UploadJob{}, false
	}
	return *j, true
}

func (u *uploadManager) Update(id string, fn func(j *generated.UploadJob)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if j, ok := u.jobs[id]; ok {
		fn(j)
	}
}
