package machine

import (
	"errors"
	"testing"
)

func TestValidateGcodePath(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"/sd/gcodes/job.nc", "/sd/gcodes/job.nc"},
		{"gcodes/sub/part.gcode", "/sd/gcodes/sub/part.gcode"},
		{"/sd/gcodes/a/b/../c.nc", "/sd/gcodes/a/c.nc"},
		{`\sd\gcodes\win.nc`, "/sd/gcodes/win.nc"},
	}
	for _, tc := range valid {
		got, err := ValidateGcodePath(tc.in)
		if err != nil {
			t.Errorf("ValidateGcodePath(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ValidateGcodePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"/sd/gcodes",
		"/sd/gcodes/",
		"/sd/config.txt",
		"/sd/config.default",
		"/sd/FIRMWARE.CUR",
		"/sd/gcodes/../../config.txt",
		"/sd/gcodes/foo\x00bar.nc",
		"/etc/passwd",
		"gcodes/a..b.nc",
	}
	for _, in := range invalid {
		if got, err := ValidateGcodePath(in); !errors.Is(err, ErrForbiddenPath) {
			t.Errorf("ValidateGcodePath(%q) = (%q, %v), want ErrForbiddenPath", in, got, err)
		}
	}
}

func TestValidateDownloadAndDirPath(t *testing.T) {
	if got, err := ValidateDownloadPath("/sd/config.txt"); err != nil || got != "/sd/config.txt" {
		t.Fatalf("expected /sd/config.txt allowed, got %q %v", got, err)
	}
	if _, err := ValidateDownloadPath("/etc/shadow"); !errors.Is(err, ErrForbiddenPath) {
		t.Fatalf("expected ErrForbiddenPath, got %v", err)
	}

	if got, err := ValidateDirPath(""); err != nil || got != "/sd/gcodes" {
		t.Fatalf("empty dir should default to /sd/gcodes, got %q %v", got, err)
	}
	if got, err := ValidateDirPath("/sd"); err != nil || got != "/sd" {
		t.Fatalf("expected /sd allowed, got %q %v", got, err)
	}
	if _, err := ValidateDirPath("/root"); !errors.Is(err, ErrForbiddenPath) {
		t.Fatalf("expected ErrForbiddenPath for /root, got %v", err)
	}
}

func TestValidateMDICommand(t *testing.T) {
	allowedSafe := []string{
		"G0 X10 Y20",
		"M3 S12000",
		"version",
		"ls /sd/gcodes",
		"M220 S100",
	}
	for _, cmd := range allowedSafe {
		if err := ValidateMDICommand(cmd, true); err != nil {
			t.Errorf("ValidateMDICommand(%q, true) unexpected error: %v", cmd, err)
		}
	}

	blockedSafe := []string{
		"",
		"   ",
		"G0 X10\nG0 Y20",
		"G0 X10\r",
		"G0 \x18 X10",
		"G0 \x00 X10",
		"rm /sd/gcodes/a.nc",
		"RM /sd/config.txt",
		"mv a b",
		"cp a b",
		"mkdir /sd/foo",
		"format",
		"config-set foo bar",
		"config-default",
		"config-restore",
		"reset",
		"update",
		"upload /sd/x",
		"download /sd/x",
	}
	for _, cmd := range blockedSafe {
		if err := ValidateMDICommand(cmd, true); !errors.Is(err, ErrForbiddenMDI) {
			t.Errorf("ValidateMDICommand(%q, true) = %v, want ErrForbiddenMDI", cmd, err)
		}
	}

	// Control bytes and newlines are ALWAYS rejected even when safeMode is off.
	if err := ValidateMDICommand("G0\x18X1", false); !errors.Is(err, ErrForbiddenMDI) {
		t.Fatalf("control byte must be blocked even with safeMode=false, got %v", err)
	}
	// Destructive console command is permitted when safeMode is explicitly disabled.
	if err := ValidateMDICommand("reset", false); err != nil {
		t.Fatalf("expected reset allowed with safeMode=false, got %v", err)
	}
}
