package transport

import "testing"

func TestParseSerialAddr(t *testing.T) {
	dev, baud, err := ParseSerialAddr("serial:///dev/ttyCarvera")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if dev != "/dev/ttyCarvera" || baud != 115200 {
		t.Fatalf("got dev=%q baud=%d", dev, baud)
	}

	dev, baud, err = ParseSerialAddr("serial:///dev/ttyCarvera?baud=230400")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if dev != "/dev/ttyCarvera" || baud != 230400 {
		t.Fatalf("got dev=%q baud=%d", dev, baud)
	}

	dev, baud, err = ParseSerialAddr("/dev/ttyUSB0")
	if err != nil || dev != "/dev/ttyUSB0" || baud != 115200 {
		t.Fatalf("got dev=%q baud=%d err=%v", dev, baud, err)
	}

	if _, _, err := ParseSerialAddr("serial:///dev/ttyCarvera?baud=abc"); err == nil {
		t.Fatalf("expected error for invalid baud")
	}
}
