package machine

import "testing"

func TestParseFirmwareVersion(t *testing.T) {
	cases := []struct {
		raw    string
		flavor FirmwareFlavor
		maj    int
		min    int
		pat    int
		tag    string
	}{
		{"2.3.1c", FlavorCommunity, 2, 3, 1, ""},
		{"2.3.1c-ctrlprio", FlavorCustom, 2, 3, 1, "ctrlprio"},
		{"2.3.1c-Dev", FlavorCommunity, 2, 3, 1, "dev"},
		{"1.0.5", FlavorStock, 1, 0, 5, ""},
		{"", FlavorUnknown, 0, 0, 0, ""},
	}
	for _, tc := range cases {
		got := ParseFirmwareVersion(tc.raw)
		if got.Flavor != tc.flavor || got.Major != tc.maj || got.Minor != tc.min || got.Patch != tc.pat || got.Tag != tc.tag {
			t.Fatalf("ParseFirmwareVersion(%q) = %+v, want flavor=%s %d.%d.%d tag=%q",
				tc.raw, got, tc.flavor, tc.maj, tc.min, tc.pat, tc.tag)
		}
	}
}

func TestEvaluateFeaturesAndOverrides(t *testing.T) {
	// Stock firmware disables community features automatically.
	stock := EvaluateFeatures("1.0.5", nil, false)
	if stock[FeatureBaudUpgrade].Enabled || stock[FeatureBaudUpgrade].Source != "firmware" {
		t.Fatalf("expected baud_upgrade disabled from firmware on stock, got %+v", stock[FeatureBaudUpgrade])
	}
	if stock[FeatureMultiplexRelay].Enabled {
		t.Fatalf("expected multiplex_relay disabled by default")
	}

	// Custom ctrlprio firmware enables all custom flags automatically.
	custom := EvaluateFeatures("2.3.1c-ctrlprio", nil, true)
	for _, f := range []string{FeatureBaudUpgrade, FeatureLsHidden, FeatureHoldReject, FeatureCtrlPriority, FeatureWPUart2Baud} {
		if !custom[f].Enabled || custom[f].Source != "firmware" {
			t.Fatalf("expected %s enabled from firmware on 2.3.1c-ctrlprio, got %+v", f, custom[f])
		}
	}
	if !custom[FeatureMultiplexRelay].Enabled {
		t.Fatalf("expected multiplex_relay enabled when server flag is true")
	}

	// ENV overrides win over firmware detection.
	ov, err := ParseFeatureOverrides("+ls_hidden,-baud_upgrade,hold_reject=on,ctrl_priority=auto")
	if err != nil {
		t.Fatalf("ParseFeatureOverrides: %v", err)
	}
	res := EvaluateFeatures("2.3.1c", ov, false)
	if !res[FeatureLsHidden].Enabled || res[FeatureLsHidden].Source != "env" {
		t.Fatalf("expected ls_hidden overridden on, got %+v", res[FeatureLsHidden])
	}
	if res[FeatureBaudUpgrade].Enabled || res[FeatureBaudUpgrade].Source != "env" {
		t.Fatalf("expected baud_upgrade overridden off, got %+v", res[FeatureBaudUpgrade])
	}
	if !res[FeatureHoldReject].Enabled || res[FeatureHoldReject].Source != "env" {
		t.Fatalf("expected hold_reject overridden on, got %+v", res[FeatureHoldReject])
	}
	if res[FeatureCtrlPriority].Enabled || res[FeatureCtrlPriority].Source != "firmware" {
		t.Fatalf("expected ctrl_priority auto->firmware disabled, got %+v", res[FeatureCtrlPriority])
	}

	// Unknown flag names and multiplex_relay override must fail explicitly.
	if _, err := ParseFeatureOverrides("-baud_upgarde"); err == nil {
		t.Fatalf("expected error for unknown feature flag typo")
	}
	if _, err := ParseFeatureOverrides("+multiplex_relay"); err == nil {
		t.Fatalf("expected error for overriding multiplex_relay via CARVERA_FEATURES")
	}
}
