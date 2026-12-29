package machine

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ValidateConfigKey verifies a Smoothieware configuration key contains only safe characters.
func ValidateConfigKey(key string) error {
	if key == "" || len(key) > 128 {
		return fmt.Errorf("invalid config key %q", key)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return fmt.Errorf("invalid character in config key %q", key)
		}
	}
	return nil
}

// ValidateConfigValue rejects empty values, whitespace, and control characters so
// `config-set sd <key> <value>` cannot inject extra tokens or commands.
func ValidateConfigValue(val string) error {
	if val == "" || len(val) > 128 {
		return fmt.Errorf("invalid config value %q", val)
	}
	for i := 0; i < len(val); i++ {
		c := val[i]
		if c <= 0x20 || c == 0x7f || c == '#' {
			return fmt.Errorf("invalid character in config value %q", val)
		}
	}
	return nil
}

// ParseConfigEntries parses Smoothieware `config-get-all -e` output (`key=value` lines).
func ParseConfigEntries(raw string) map[string]string {
	entries := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if k != "" {
			entries[k] = v
		}
	}
	return entries
}

// GetFirmwareConfig reads all entries from /sd/config.txt via `config-get-all -e` (read-only).
// Carvera firmware streams `key=value\n` as normal text lines (PTYPE_NORMAL_INFO) terminated by EOT (0x04).
func (m *Manager) GetFirmwareConfig() (map[string]string, error) {
	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()

	lines, err := m.execCommandLocked("config-get-all -e", 2500*time.Millisecond)
	if err != nil {
		return nil, err
	}
	return ParseConfigEntries(strings.Join(lines, "\n")), nil
}

// SetFirmwareConfig persists one or more configuration keys on /sd/config.txt via
// `config-set sd <key> <value>` and invalidates the in-memory anchor cache.
func (m *Manager) SetFirmwareConfig(values map[string]string) ([]string, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("no config values provided")
	}
	keys := make([]string, 0, len(values))
	for k, v := range values {
		if err := ValidateConfigKey(k); err != nil {
			return nil, err
		}
		if err := ValidateConfigValue(v); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	if err := m.checkWritable(); err != nil {
		return nil, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()

	updated := make([]string, 0, len(keys))
	for _, k := range keys {
		cmd := fmt.Sprintf("config-set sd %s %s", k, values[k])
		lines, err := m.execCommandLocked(cmd, 2500*time.Millisecond)
		if err != nil {
			return updated, err
		}
		if err := checkFirmwareLinesError("config-set "+k, lines); err != nil {
			return updated, err
		}
		updated = append(updated, k)
	}

	// Force GET /api/v1/anchors to re-read updated anchor/laser offsets on next call.
	m.mu.Lock()
	m.cachedAnchors = nil
	m.mu.Unlock()
	return updated, nil
}
