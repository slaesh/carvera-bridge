package protocol

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestRealCarvera04180VersionFrame(t *testing.T) {
	// Real frame captured live from Carvera_04180 (192.168.178.149:2222)
	raw, err := hex.DecodeString("866800139076657273696f6e203d20312e302e390af81f55aa")
	if err != nil {
		t.Fatalf("hex decode: %v", err)
	}

	s := NewSession(ProtoMakera)
	msgs := s.Feed(raw, true)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Kind != MessageLine || msgs[0].Text != "version = 1.0.9" {
		t.Fatalf("unexpected message: %+v", msgs[0])
	}
}

func TestFrameRoundTripAndCorruption(t *testing.T) {
	frame := BuildFrame(PTypeCtrlMulti, []byte("M375.1"))
	if frame[0] != FrameHeaderHi || frame[1] != FrameHeaderLo {
		t.Fatalf("bad header: %x", frame[:2])
	}
	if frame[len(frame)-2] != FrameEndHi || frame[len(frame)-1] != FrameEndLo {
		t.Fatalf("bad footer: %x", frame[len(frame)-2:])
	}

	// Byte-by-byte feeding with junk prefix
	d := NewFrameDecoder()
	stream := append([]byte{0x00, 0xFF, 0x86, 0x11}, frame...)
	var got []Frame
	for _, b := range stream {
		got = append(got, d.Feed([]byte{b})...)
	}
	if len(got) != 1 || got[0].Type != PTypeCtrlMulti || string(got[0].Payload) != "M375.1" {
		t.Fatalf("unexpected frames: %+v", got)
	}

	// Corrupt CRC byte -> must be rejected
	bad := append([]byte(nil), frame...)
	bad[len(bad)-3] ^= 0xFF
	if f := d.Feed(bad); len(f) != 0 {
		t.Fatalf("corrupted frame should be dropped, got %+v", f)
	}
}

func TestCommandAndFileFramingInvariants(t *testing.T) {
	s := NewSession(ProtoMakera)
	encoded := s.EncodeCommand("version\r\nM375.1\n")
	d := NewFrameDecoder()
	frames := d.Feed(encoded)
	if len(frames) != 2 {
		t.Fatalf("expected 2 CTRL_MULTI frames, got %d", len(frames))
	}
	if string(frames[0].Payload) != "version" || string(frames[1].Payload) != "M375.1" {
		t.Fatalf("CTRL_MULTI must split lines and strip trailing LF: %+v", frames)
	}

	fileCmd := s.EncodeFileCommand("download /sd/config.txt")
	fFrames := d.Feed(fileCmd)
	if len(fFrames) != 1 || fFrames[0].Type != PTypeFileStart || !bytes.HasSuffix(fFrames[0].Payload, []byte("\n")) {
		t.Fatalf("FILE_START must end with LF: %+v", fFrames)
	}
}

func TestEscapePath(t *testing.T) {
	got := EscapePath("/sd/gcodes/my board?1&2!3~4.nc")
	want := "/sd/gcodes/my\x01board\x021\x032\x043\x054.nc"
	if got != want {
		t.Fatalf("EscapePath mismatch: got %q want %q", got, want)
	}
}

func TestParseStatusLine(t *testing.T) {
	line := "<Run|MPos:68.9980,-49.9240,40.0000,12.3456|WPos:58.9980,-39.9240,30.0000,5.3|R:90.0|G:1|F:400.0,400.0,100|S:12000.0,12000.0,100.0,1,34.5,0,0,0,1,0|T:5,-12.45,-1,3.175|W:4.02|L:0,0,0,0.0,1.0|P:412,38,94,1|A:0|O:0.03|CC:41,0.4,0.8,0.01|H:0>"
	st, err := ParseStatusLine(line)
	if err != nil {
		t.Fatalf("ParseStatusLine: %v", err)
	}
	if st.State != "Run" || st.MPos.X != 68.998 || st.WPos.A != 5.3 || st.RotationAngle != 90 {
		t.Fatalf("unexpected basic fields: %+v", st)
	}
	if st.Spindle == nil || st.Spindle.CurrentRpm != 12000 || *st.Spindle.TempC != 34.5 || *st.Spindle.ExtOutMode != 1 {
		t.Fatalf("unexpected spindle: %+v", st.Spindle)
	}
	if st.Tool == nil || st.Tool.Current != 5 || st.Tool.TLO != -12.45 {
		t.Fatalf("unexpected tool: %+v", st.Tool)
	}
	if st.Job == nil || !st.Job.Playing || st.Job.Percent != 38 {
		t.Fatalf("unexpected job: %+v", st.Job)
	}
	if st.CutterComp == nil || st.CutterComp.Mode != 41 || st.CutterComp.Radius != 0.4 {
		t.Fatalf("unexpected cutter comp: %+v", st.CutterComp)
	}
}
