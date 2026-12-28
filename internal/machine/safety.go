package machine

import (
	"errors"
	"path"
	"strings"
)

var (
	ErrForbiddenPath = errors.New("path blocked by safety policy")
	ErrForbiddenMDI  = errors.New("command blocked by safe-mode policy")
)

// ValidateDownloadPath permits read-only downloads strictly under /sd/.
func ValidateDownloadPath(raw string) (string, error) {
	cleaned := cleanSDPath(raw)
	if cleaned == "" || !strings.HasPrefix(cleaned, "/sd/") {
		return "", ErrForbiddenPath
	}
	return cleaned, nil
}

// ValidateGcodePath permits uploads, deletions, and play strictly under /sd/gcodes/.
func ValidateGcodePath(raw string) (string, error) {
	cleaned := cleanSDPath(raw)
	if cleaned == "" || !strings.HasPrefix(cleaned, "/sd/gcodes/") || cleaned == "/sd/gcodes/" {
		return "", ErrForbiddenPath
	}
	return cleaned, nil
}

// ValidateDirPath permits directory listings strictly under /sd or /sd/...
func ValidateDirPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "/sd/gcodes", nil
	}
	cleaned := cleanSDPath(raw)
	if cleaned != "/sd" && !strings.HasPrefix(cleaned, "/sd/") {
		return "", ErrForbiddenPath
	}
	return cleaned, nil
}

func cleanSDPath(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if s == "" || strings.ContainsRune(s, 0) {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/sd/" + s
	}
	cleaned := path.Clean(s)
	if strings.Contains(cleaned, "..") {
		return ""
	}
	return cleaned
}

var blockedMDIPrefixes = []string{
	"rm ",
	"mv ",
	"format",
	"config-default",
	"config-restore",
	"update",
	"upload ",
	"download ",
}

// ValidateMDICommand blocks destructive SD/firmware commands when safeMode is active.
func ValidateMDICommand(cmd string, safeMode bool) error {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return ErrForbiddenMDI
	}
	if !safeMode {
		return nil
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range blockedMDIPrefixes {
		if strings.HasPrefix(lower, prefix) || lower == strings.TrimSpace(prefix) {
			return ErrForbiddenMDI
		}
	}
	return nil
}
