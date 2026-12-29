package machine

import (
	"testing"
)

func TestParseAndValidateConfig(t *testing.T) {
	raw := `
# comment line
laser_module_offset_x=-37.3
laser_module_offset_z=-45.0
coordinate.anchor1_x=-360.158
invalid_line_without_equals
`
	entries := ParseConfigEntries(raw)
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d: %+v", len(entries), entries)
	}
	if entries["laser_module_offset_z"] != "-45.0" {
		t.Fatalf("unexpected z offset: %q", entries["laser_module_offset_z"])
	}

	if err := ValidateConfigKey("laser_module_offset_z"); err != nil {
		t.Fatalf("expected valid key, got %v", err)
	}
	for _, bad := range []string{"", "bad key", "foo\nbar", "a;b"} {
		if err := ValidateConfigKey(bad); err == nil {
			t.Errorf("expected error for bad key %q", bad)
		}
	}

	if err := ValidateConfigValue("-43.25"); err != nil {
		t.Fatalf("expected valid value, got %v", err)
	}
	for _, bad := range []string{"", "1 2", "1\n2", "val#comment"} {
		if err := ValidateConfigValue(bad); err == nil {
			t.Errorf("expected error for bad value %q", bad)
		}
	}
}

func TestManagerGetAndSetFirmwareConfig(t *testing.T) {
	_, mgr := newMockManager(t, true)

	// Seed cached anchors to verify SetFirmwareConfig invalidates the cache.
	mgr.mu.Lock()
	mgr.cachedAnchors = &AnchorsInfo{LaserOffset: AnchorPoint3D{Z: -45.0}}
	mgr.mu.Unlock()

	updated, err := mgr.SetFirmwareConfig(map[string]string{
		"laser_module_offset_z": "-42.5",
	})
	if err != nil {
		t.Fatalf("SetFirmwareConfig: %v", err)
	}
	if len(updated) != 1 || updated[0] != "laser_module_offset_z" {
		t.Fatalf("unexpected updated keys: %+v", updated)
	}

	mgr.mu.Lock()
	cacheAfter := mgr.cachedAnchors
	mgr.mu.Unlock()
	if cacheAfter != nil {
		t.Fatalf("expected cachedAnchors invalidated after SetFirmwareConfig")
	}

	entries, err := mgr.GetFirmwareConfig()
	if err != nil {
		t.Fatalf("GetFirmwareConfig: %v", err)
	}
	if entries["laser_module_offset_z"] != "-42.5" {
		t.Fatalf("expected persisted value -42.5, got %q", entries["laser_module_offset_z"])
	}
}
