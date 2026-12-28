package protocol

import "testing"

func TestParseParserState(t *testing.T) {
	ps, err := ParseParserState("[G0 G54 G17 G21 G90 G94 M0 M5 M9 T0 F0. S0.]")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ps.WCS != "G54" || ps.Plane != "G17" || ps.Units != "G21" || ps.DistanceMode != "G90" {
		t.Fatalf("unexpected parser state: %+v", ps)
	}

	ps2, err := ParseParserState("[GC:G1 G55 G18 G20 G91]")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ps2.WCS != "G55" || ps2.Plane != "G18" || ps2.Units != "G20" || ps2.DistanceMode != "G91" {
		t.Fatalf("unexpected parser state (GC prefix): %+v", ps2)
	}

	if _, err := ParseParserState("ok"); err == nil {
		t.Fatal("expected error for non-bracket line")
	}
}
