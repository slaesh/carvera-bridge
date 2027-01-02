package machine

import (
	"fmt"
	"strconv"
	"strings"
)

// FirmwareFlavor identifies the firmware lineage detected from the `version` string.
type FirmwareFlavor string

const (
	FlavorUnknown   FirmwareFlavor = "unknown"
	FlavorStock     FirmwareFlavor = "stock"
	FlavorCommunity FirmwareFlavor = "community"
	FlavorCustom    FirmwareFlavor = "custom"
)

// ParsedFirmwareVersion holds structured version info extracted from Carvera `version = ...`.
type ParsedFirmwareVersion struct {
	Raw    string
	Major  int
	Minor  int
	Patch  int
	Flavor FirmwareFlavor
	Tag    string
}

// ParseFirmwareVersion parses version strings such as "2.3.1c", "2.3.1c-ctrlprio", or "1.0.5".
func ParseFirmwareVersion(raw string) ParsedFirmwareVersion {
	s := strings.TrimSpace(raw)
	out := ParsedFirmwareVersion{Raw: s, Flavor: FlavorUnknown}
	if s == "" {
		return out
	}

	// Split optional suffix tag (e.g. "2.3.1c-ctrlprio" -> base="2.3.1c", tag="ctrlprio")
	base := s
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		base = s[:idx]
		out.Tag = strings.ToLower(strings.TrimSpace(s[idx+1:]))
	}

	isCommunity := false
	lowerBase := strings.ToLower(base)
	if strings.HasSuffix(lowerBase, "c") {
		isCommunity = true
		base = base[:len(base)-1]
	}

	parts := strings.Split(base, ".")
	if len(parts) < 2 {
		return out
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat := 0
	var err3 error
	if len(parts) >= 3 {
		pat, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil {
		return out
	}
	out.Major = maj
	out.Minor = min
	out.Patch = pat

	switch {
	case isCommunity && out.Tag != "" && out.Tag != "dev":
		out.Flavor = FlavorCustom
	case isCommunity:
		out.Flavor = FlavorCommunity
	default:
		out.Flavor = FlavorStock
	}
	return out
}

// AtLeast returns true if the parsed version is >= major.minor.patch.
func (v ParsedFirmwareVersion) AtLeast(major, minor, patch int) bool {
	if v.Flavor == FlavorUnknown {
		return false
	}
	if v.Major != major {
		return v.Major > major
	}
	if v.Minor != minor {
		return v.Minor > minor
	}
	return v.Patch >= patch
}

// FeatureOverride represents an explicit operator override for a feature flag.
type FeatureOverride int

const (
	OverrideAuto FeatureOverride = iota
	OverrideOn
	OverrideOff
)

// FeatureStatus describes the resolved state and provenance of a single feature flag.
type FeatureStatus struct {
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"` // "env", "firmware", or "default"
}

// Known feature flag identifiers.
const (
	FeatureBaudUpgrade    = "baud_upgrade"
	FeatureLsHidden       = "ls_hidden"
	FeatureHoldReject     = "hold_reject"
	FeatureCtrlPriority   = "ctrl_priority"
	FeatureWPUart2Baud    = "wp_uart2_baud"
	FeatureMultiplexRelay = "multiplex_relay"
)

var validOverrideFeatures = map[string]bool{
	FeatureBaudUpgrade:  true,
	FeatureLsHidden:     true,
	FeatureHoldReject:   true,
	FeatureCtrlPriority: true,
	FeatureWPUart2Baud:  true,
}

func validateOverrideName(name string) error {
	if name == FeatureMultiplexRelay {
		return fmt.Errorf("feature %q is controlled by CARVERA_RELAY_MODE, not CARVERA_FEATURES", name)
	}
	if !validOverrideFeatures[name] {
		return fmt.Errorf("unknown feature flag %q", name)
	}
	return nil
}

// ParseFeatureOverrides parses CARVERA_FEATURES syntax:
//   - "+flag" or "flag=on" or "flag=true" or "flag=1"   -> OverrideOn
//   - "-flag" or "flag=off" or "flag=false" or "flag=0" -> OverrideOff
//   - "flag=auto"                                        -> OverrideAuto
func ParseFeatureOverrides(spec string) (map[string]FeatureOverride, error) {
	out := make(map[string]FeatureOverride)
	for _, rawTok := range strings.Split(spec, ",") {
		tok := strings.TrimSpace(strings.ToLower(rawTok))
		if tok == "" {
			continue
		}
		switch {
		case strings.HasPrefix(tok, "+"):
			name := strings.TrimSpace(tok[1:])
			if name == "" {
				return nil, fmt.Errorf("invalid feature token %q", rawTok)
			}
			if err := validateOverrideName(name); err != nil {
				return nil, err
			}
			out[name] = OverrideOn
		case strings.HasPrefix(tok, "-"):
			name := strings.TrimSpace(tok[1:])
			if name == "" {
				return nil, fmt.Errorf("invalid feature token %q", rawTok)
			}
			if err := validateOverrideName(name); err != nil {
				return nil, err
			}
			out[name] = OverrideOff
		case strings.Contains(tok, "="):
			k, v, _ := strings.Cut(tok, "=")
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k == "" {
				return nil, fmt.Errorf("invalid feature token %q", rawTok)
			}
			if err := validateOverrideName(k); err != nil {
				return nil, err
			}
			switch v {
			case "on", "true", "1", "yes":
				out[k] = OverrideOn
			case "off", "false", "0", "no":
				out[k] = OverrideOff
			case "auto":
				out[k] = OverrideAuto
			default:
				return nil, fmt.Errorf("invalid feature value %q for %q", v, k)
			}
		default:
			if err := validateOverrideName(tok); err != nil {
				return nil, err
			}
			out[tok] = OverrideOn
		}
	}
	return out, nil
}

// EvaluateFeatures resolves all known feature flags from firmware version/flavor and ENV overrides.
func EvaluateFeatures(fwRaw string, overrides map[string]FeatureOverride, multiplexEnabled bool) map[string]FeatureStatus {
	fw := ParseFirmwareVersion(fwRaw)
	isCommOrCustom := fw.Flavor == FlavorCommunity || fw.Flavor == FlavorCustom
	tag := fw.Tag

	resolve := func(name string, fwAuto bool, hasFwRule bool, fallback bool) FeatureStatus {
		if ov, ok := overrides[name]; ok && ov != OverrideAuto {
			return FeatureStatus{Enabled: ov == OverrideOn, Source: "env"}
		}
		if hasFwRule && fw.Flavor != FlavorUnknown {
			return FeatureStatus{Enabled: fwAuto, Source: "firmware"}
		}
		return FeatureStatus{Enabled: fallback, Source: "default"}
	}

	return map[string]FeatureStatus{
		FeatureBaudUpgrade: resolve(
			FeatureBaudUpgrade,
			isCommOrCustom && fw.AtLeast(2, 1, 0),
			true,
			false,
		),
		FeatureLsHidden: resolve(
			FeatureLsHidden,
			isCommOrCustom && (strings.Contains(tag, "lsa") || strings.Contains(tag, "baud2") || strings.Contains(tag, "ctrlprio")),
			true,
			false,
		),
		FeatureHoldReject: resolve(
			FeatureHoldReject,
			isCommOrCustom && strings.Contains(tag, "ctrlprio"),
			true,
			false,
		),
		FeatureCtrlPriority: resolve(
			FeatureCtrlPriority,
			isCommOrCustom && strings.Contains(tag, "ctrlprio"),
			true,
			false,
		),
		FeatureWPUart2Baud: resolve(
			FeatureWPUart2Baud,
			isCommOrCustom && (strings.Contains(tag, "baud2") || strings.Contains(tag, "ctrlprio")),
			true,
			false,
		),
		FeatureMultiplexRelay: FeatureStatus{
			Enabled: multiplexEnabled,
			Source: func() string {
				if multiplexEnabled {
					return "config"
				}
				return "default"
			}(),
		},
	}
}
