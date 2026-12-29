package machine

import (
	"fmt"
	"sync"
	"time"
)

// LogRing holds recent diagnostic log lines for GET /api/v1/logs.
type LogRing struct {
	mu    sync.Mutex
	lines []string
	max   int
	level string
}

func NewLogRing(maxLines int, level string) *LogRing {
	if maxLines <= 0 {
		maxLines = 500
	}
	return &LogRing{
		lines: make([]string, 0, maxLines),
		max:   maxLines,
		level: normalizeLogLevel(level),
	}
}

func levelRank(l string) int {
	switch l {
	case "error":
		return 3
	case "warn":
		return 2
	case "info":
		return 1
	case "debug":
		return 0
	default:
		return 1
	}
}

func (r *LogRing) SetLevel(level string) {
	r.mu.Lock()
	r.level = normalizeLogLevel(level)
	r.mu.Unlock()
}

func (r *LogRing) Level() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.level
}

func (r *LogRing) Add(level, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if levelRank(level) < levelRank(r.level) {
		return
	}
	entry := fmt.Sprintf("%s [%s] %s", time.Now().UTC().Format("15:04:05.000"), level, msg)
	if len(r.lines) >= r.max {
		copy(r.lines, r.lines[1:])
		r.lines[len(r.lines)-1] = entry
		return
	}
	r.lines = append(r.lines, entry)
}

func (r *LogRing) Recent(limit int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit <= 0 || limit > len(r.lines) {
		limit = len(r.lines)
	}
	out := make([]string, limit)
	copy(out, r.lines[len(r.lines)-limit:])
	return out
}
