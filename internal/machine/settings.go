package machine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// RuntimeSettings contains live-configurable bridge timing and protocol parameters.
type RuntimeSettings struct {
	PollRunMs              int    `json:"pollRunMs"`
	PollIdleMs             int    `json:"pollIdleMs"`
	PollAlarmMs            int    `json:"pollAlarmMs"`
	ConnectFlushEnabled    bool   `json:"connectFlushEnabled"`
	ConnectFlushCount      int    `json:"connectFlushCount"`
	ParserStatePollEnabled bool   `json:"parserStatePollEnabled"`
	ParserStatePollEveryN  int    `json:"parserStatePollEveryN"`
	LogLevel               string `json:"logLevel"`
}

// RuntimeSettingsPatch allows partial updates via PATCH /api/v1/settings.
type RuntimeSettingsPatch struct {
	PollRunMs              *int    `json:"pollRunMs,omitempty"`
	PollIdleMs             *int    `json:"pollIdleMs,omitempty"`
	PollAlarmMs            *int    `json:"pollAlarmMs,omitempty"`
	ConnectFlushEnabled    *bool   `json:"connectFlushEnabled,omitempty"`
	ConnectFlushCount      *int    `json:"connectFlushCount,omitempty"`
	ParserStatePollEnabled *bool   `json:"parserStatePollEnabled,omitempty"`
	ParserStatePollEveryN  *int    `json:"parserStatePollEveryN,omitempty"`
	LogLevel               *string `json:"logLevel,omitempty"`
}

func DefaultRuntimeSettings() RuntimeSettings {
	return RuntimeSettings{
		PollRunMs:              250,
		PollIdleMs:             1000,
		PollAlarmMs:            2000,
		ConnectFlushEnabled:    true,
		ConnectFlushCount:      2,
		ParserStatePollEnabled: true,
		ParserStatePollEveryN:  5,
		LogLevel:               "info",
	}
}

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func normalizeLogLevel(level string) string {
	switch level {
	case "error", "warn", "info", "debug":
		return level
	default:
		return "info"
	}
}

func (s *RuntimeSettings) Normalize() {
	s.PollRunMs = clampInt(s.PollRunMs, 50, 5000)
	s.PollIdleMs = clampInt(s.PollIdleMs, 100, 10000)
	s.PollAlarmMs = clampInt(s.PollAlarmMs, 200, 15000)
	s.ConnectFlushCount = clampInt(s.ConnectFlushCount, 1, 5)
	s.ParserStatePollEveryN = clampInt(s.ParserStatePollEveryN, 1, 60)
	s.LogLevel = normalizeLogLevel(s.LogLevel)
}

func (s RuntimeSettings) PollIntervalForState(state string) time.Duration {
	switch state {
	case "Run", "Jog", "Home":
		return time.Duration(s.PollRunMs) * time.Millisecond
	case "Idle":
		return time.Duration(s.PollIdleMs) * time.Millisecond
	default:
		return time.Duration(s.PollAlarmMs) * time.Millisecond
	}
}

type SettingsStore struct {
	mu       sync.RWMutex
	path     string
	settings RuntimeSettings
	onChange func(RuntimeSettings)
}

func NewSettingsStore(defaults RuntimeSettings, filePath string) *SettingsStore {
	defaults.Normalize()
	st := &SettingsStore{
		path:     filePath,
		settings: defaults,
	}
	if filePath != "" {
		if raw, err := os.ReadFile(filePath); err == nil {
			var loaded RuntimeSettings
			if json.Unmarshal(raw, &loaded) == nil {
				loaded.Normalize()
				st.settings = loaded
			}
		}
	}
	return st
}

func (s *SettingsStore) OnChange(fn func(RuntimeSettings)) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *SettingsStore) Get() RuntimeSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *SettingsStore) ApplyPatch(patch RuntimeSettingsPatch) (RuntimeSettings, error) {
	s.mu.Lock()
	next := s.settings
	if patch.PollRunMs != nil {
		next.PollRunMs = *patch.PollRunMs
	}
	if patch.PollIdleMs != nil {
		next.PollIdleMs = *patch.PollIdleMs
	}
	if patch.PollAlarmMs != nil {
		next.PollAlarmMs = *patch.PollAlarmMs
	}
	if patch.ConnectFlushEnabled != nil {
		next.ConnectFlushEnabled = *patch.ConnectFlushEnabled
	}
	if patch.ConnectFlushCount != nil {
		next.ConnectFlushCount = *patch.ConnectFlushCount
	}
	if patch.ParserStatePollEnabled != nil {
		next.ParserStatePollEnabled = *patch.ParserStatePollEnabled
	}
	if patch.ParserStatePollEveryN != nil {
		next.ParserStatePollEveryN = *patch.ParserStatePollEveryN
	}
	if patch.LogLevel != nil {
		switch *patch.LogLevel {
		case "error", "warn", "info", "debug":
			next.LogLevel = *patch.LogLevel
		default:
			s.mu.Unlock()
			return s.settings, fmt.Errorf("invalid logLevel %q", *patch.LogLevel)
		}
	}
	next.Normalize()
	s.settings = next
	cb := s.onChange
	filePath := s.path
	s.mu.Unlock()

	if filePath != "" {
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			return next, fmt.Errorf("create settings dir: %w", err)
		}
		b, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return next, err
		}
		if err := os.WriteFile(filePath, b, 0o644); err != nil {
			return next, fmt.Errorf("write settings file: %w", err)
		}
	}
	if cb != nil {
		cb(next)
	}
	return next, nil
}
