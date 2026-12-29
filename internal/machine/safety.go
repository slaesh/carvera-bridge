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

var blockedMDICommands = map[string]bool{
	"rm":             true,
	"mv":             true,
	"cp":             true,
	"mkdir":          true,
	"format":         true,
	"config-set":     true,
	"config-default": true,
	"config-restore": true,
	"reset":          true,
	"update":         true,
	"upload":         true,
	"download":       true,
}

// ValidateMDICommand blocks destructive SD/firmware commands and control bytes when safeMode is active.
func ValidateMDICommand(cmd string, safeMode bool) error {
	if strings.ContainsAny(cmd, "\r\n") {
		return ErrForbiddenMDI
	}
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return ErrForbiddenMDI
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return ErrForbiddenMDI
		}
	}
	if !safeMode {
		return nil
	}
	fields := strings.Fields(strings.ToLower(trimmed))
	if len(fields) == 0 {
		return ErrForbiddenMDI
	}
	if blockedMDICommands[fields[0]] {
		return ErrForbiddenMDI
	}
	return nil
}
