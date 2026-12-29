package protocol

import "testing"

func TestParseDiagnoseReport(t *testing.T) {
	raw := "{S:0,5000|L:0,0|F:1,40|V:0,1|G:1|T:0|R:1|E:0,0,0,0,0,1|P:0,0|A:1,0|I:0|RSSI:-57}"
	ds, err := ParseDiagnoseReport(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ds.LightOn == nil || !*ds.LightOn {
		t.Fatalf("expected LightOn=true, got %v", ds.LightOn)
	}
	if ds.AirOn == nil || !*ds.AirOn {
		t.Fatalf("expected AirOn=true, got %v", ds.AirOn)
	}
	if ds.SpindleFanOn == nil || !*ds.SpindleFanOn {
		t.Fatalf("expected SpindleFanOn=true, got %v", ds.SpindleFanOn)
	}
	if ds.VacuumOn == nil || *ds.VacuumOn {
		t.Fatalf("expected VacuumOn=false, got %v", ds.VacuumOn)
	}
	if ds.CoverOpen == nil || !*ds.CoverOpen {
		t.Fatalf("expected CoverOpen=true, got %v", ds.CoverOpen)
	}
	if ds.AtcHome == nil || !*ds.AtcHome {
		t.Fatalf("expected AtcHome=true, got %v", ds.AtcHome)
	}
	if ds.RSSI == nil || *ds.RSSI != -57 {
		t.Fatalf("expected RSSI=-57, got %v", ds.RSSI)
	}
	if _, err := ParseDiagnoseReport("not a diagnose line"); err == nil {
		t.Fatalf("expected error for malformed diagnose report")
	}
}
