package transport

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const (
	DefaultSerialBaud          = 115200
	DefaultHighSpeedSerialBaud = 1500000
)

// ParseSerialAddr parses "serial:///dev/ttyCarvera?baud=115200" or "/dev/ttyCarvera".
func ParseSerialAddr(raw string) (device string, baud int, err error) {
	baud = DefaultSerialBaud
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "serial://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", 0, fmt.Errorf("parse serial address %q: %w", raw, err)
		}
		if u.Host != "" && u.Path != "" {
			device = u.Host + u.Path
		} else {
			device = u.Path
		}
		if q := u.Query().Get("baud"); q != "" {
			b, err := strconv.Atoi(q)
			if err != nil || b <= 0 {
				return "", 0, fmt.Errorf("invalid baud rate %q", q)
			}
			baud = b
		}
	} else {
		device = s
	}
	if device == "" {
		return "", 0, fmt.Errorf("empty serial device path in %q", raw)
	}
	return device, baud, nil
}

// IsSerialAddr reports whether raw refers to a serial device transport.
func IsSerialAddr(raw string) bool {
	s := strings.TrimSpace(raw)
	return strings.HasPrefix(s, "serial://") || strings.HasPrefix(s, "/dev/")
}
