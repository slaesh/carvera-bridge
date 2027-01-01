package protocol

import (
	"encoding/binary"
	"strings"
)

const (
	FrameHeaderHi byte = 0x86
	FrameHeaderLo byte = 0x68
	FrameEndHi    byte = 0x55
	FrameEndLo    byte = 0xAA

	PTypeCtrlSingle byte = 0xA1
	PTypeCtrlMulti  byte = 0xA2
	PTypeFileStart  byte = 0xB0
	PTypeFileMD5    byte = 0xB1
	PTypeFileView   byte = 0xB2
	PTypeFileData   byte = 0xB3
	PTypeFileEnd    byte = 0xB4
	PTypeFileCan    byte = 0xB5
	PTypeFileRetry  byte = 0xB6
	PTypeConfigBeg  byte = 0xD1
	PTypeConfigEnd  byte = 0xD4
	PTypeConfigCan  byte = 0xD5
	PTypeFactBeg    byte = 0xE1
	PTypeFactEnd    byte = 0xE4
	PTypeFactCan    byte = 0xE5
	PTypePlayBeg    byte = 0xF1
	PTypePlayEnd    byte = 0xF4
	PTypePlayCan    byte = 0xF5
	PTypeGotoBeg    byte = 0xF6
	PTypeStatusRes  byte = 0x81
	PTypeDiagRes    byte = 0x82
	PTypeLoadInfo   byte = 0x83
	PTypeLoadFinish byte = 0x84
	PTypeLoadError  byte = 0x85
	PTypeNormalInfo byte = 0x90

	MaxFrameDataLength = 8200
)

// MessageKind mirrors Carvera_Controller/protocols/messages.py.
type MessageKind int

const (
	MessageLine MessageKind = iota
	MessageLoadChunk
	MessageLoadEOF
	MessageLoadError
)

// ParsedMessage is a single logical message emitted by the protocol decoder.
type ParsedMessage struct {
	Kind MessageKind
	Text string
}

// Frame is a CRC-validated Makera binary frame.
type Frame struct {
	Type    byte
	Payload []byte
}

// BuildFrame encodes a Makera binary frame (big-endian):
//
//	header(2) | length(2) | type(1) | payload(N) | crc16(2) | footer(2)
//
// length = 1 + len(payload) + 2; CRC covers length + type + payload.
func BuildFrame(ptype byte, payload []byte) []byte {
	dataLen := 1 + len(payload) + 2
	out := make([]byte, 2+2+dataLen+2)
	out[0] = FrameHeaderHi
	out[1] = FrameHeaderLo
	binary.BigEndian.PutUint16(out[2:4], uint16(dataLen))
	out[4] = ptype
	copy(out[5:5+len(payload)], payload)
	crc := CRC16CCITT(out[2 : 5+len(payload)])
	binary.BigEndian.PutUint16(out[5+len(payload):7+len(payload)], crc)
	out[len(out)-2] = FrameEndHi
	out[len(out)-1] = FrameEndLo
	return out
}

type frameState int

const (
	stateWaitHeader frameState = iota
	stateReadLength
	stateReadData
	stateCheckFooter
)

// FrameDecoder parses raw bytes into CRC-validated Frames.
type FrameDecoder struct {
	state       frameState
	headerBuf   [2]byte
	footerBuf   [2]byte
	bytesNeeded int
	packetData  []byte
}

func NewFrameDecoder() *FrameDecoder {
	return &FrameDecoder{state: stateWaitHeader}
}

func (d *FrameDecoder) Reset() {
	d.state = stateWaitHeader
	d.headerBuf = [2]byte{}
	d.footerBuf = [2]byte{}
	d.bytesNeeded = 0
	d.packetData = d.packetData[:0]
}

// InFrame returns true when the decoder is currently mid-frame.
func (d *FrameDecoder) InFrame() bool {
	return d.state != stateWaitHeader
}

// Feed consumes raw bytes and returns every valid CRC-checked frame found.
func (d *FrameDecoder) Feed(data []byte) []Frame {
	var out []Frame
	for _, b := range data {
		if f, ok := d.feedByte(b); ok {
			out = append(out, f)
		}
	}
	return out
}

func (d *FrameDecoder) feedByte(b byte) (Frame, bool) {
	switch d.state {
	case stateWaitHeader:
		d.headerBuf[0] = d.headerBuf[1]
		d.headerBuf[1] = b
		if d.headerBuf[0] == FrameHeaderHi && d.headerBuf[1] == FrameHeaderLo {
			d.state = stateReadLength
			d.bytesNeeded = 2
			d.packetData = d.packetData[:0]
		}
	case stateReadLength:
		d.packetData = append(d.packetData, b)
		d.bytesNeeded--
		if d.bytesNeeded == 0 {
			expected := int(binary.BigEndian.Uint16(d.packetData[0:2]))
			if expected >= 3 && expected <= MaxFrameDataLength {
				d.state = stateReadData
				d.bytesNeeded = expected
			} else {
				d.state = stateWaitHeader
				d.packetData = d.packetData[:0]
			}
		}
	case stateReadData:
		d.packetData = append(d.packetData, b)
		d.bytesNeeded--
		if d.bytesNeeded == 0 {
			d.state = stateCheckFooter
			d.bytesNeeded = 2
		}
	case stateCheckFooter:
		d.footerBuf[0] = d.footerBuf[1]
		d.footerBuf[1] = b
		d.bytesNeeded--
		if d.bytesNeeded != 0 {
			return Frame{}, false
		}
		d.state = stateWaitHeader
		validFooter := d.footerBuf[0] == FrameEndHi && d.footerBuf[1] == FrameEndLo
		if !validFooter || len(d.packetData) < 5 {
			d.packetData = d.packetData[:0]
			return Frame{}, false
		}
		calc := CRC16CCITT(d.packetData[:len(d.packetData)-2])
		recv := binary.BigEndian.Uint16(d.packetData[len(d.packetData)-2:])
		if calc != recv {
			d.packetData = d.packetData[:0]
			return Frame{}, false
		}
		ptype := d.packetData[2]
		payload := make([]byte, len(d.packetData)-5)
		copy(payload, d.packetData[3:len(d.packetData)-2])
		d.packetData = d.packetData[:0]
		return Frame{Type: ptype, Payload: payload}, true
	}
	return Frame{}, false
}

// EscapeCommand applies Carvera wire escaping for special characters in text commands.
func EscapeCommand(value string) string {
	r := strings.NewReplacer(
		"?", "\x02",
		"&", "\x03",
		"!", "\x04",
		"~", "\x05",
	)
	return r.Replace(value)
}

// EscapePath replaces spaces with \x01 and escapes special Carvera command characters.
func EscapePath(path string) string {
	normalized := strings.ReplaceAll(path, "\\", "/")
	normalized = strings.ReplaceAll(normalized, " ", "\x01")
	return EscapeCommand(normalized)
}

// IsLoadCommand returns true for Makera shell commands whose responses are framed
// as PTYPE_LOAD_INFO (0x83) chunks terminated by PTYPE_LOAD_FINISH (0x84) / PTYPE_LOAD_ERROR (0x85).
func IsLoadCommand(cmd string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(cmd))
	if trimmed == "" {
		return false
	}
	fields := strings.Fields(trimmed)
	switch fields[0] {
	case "ls", "rm", "mv", "mkdir":
		return true
	case "wlan":
		// Firmware only emits PTYPE_LOAD_FINISH/ERROR when -e is passed (SimpleShell.cpp).
		for _, f := range fields[1:] {
			if f == "-e" {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// IsConfigGetAllCommand returns true for `config-get-all` commands whose response streams
// across multiple PTYPE_NORMAL_INFO (0x90) frames terminated by a raw EOT (0x04) byte.
func IsConfigGetAllCommand(cmd string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(cmd))
	return trimmed == "config-get-all" || strings.HasPrefix(trimmed, "config-get-all ")
}

// IsBaudCommand returns true for runtime `baud ...` commands.
func IsBaudCommand(cmd string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(cmd))
	return trimmed == "baud" || strings.HasPrefix(trimmed, "baud ")
}

// IsDiagnoseCommand returns true for text `diagnose` requests.
func IsDiagnoseCommand(cmd string) bool {
	return strings.TrimSpace(strings.ToLower(cmd)) == "diagnose"
}

// IsTransferStartType returns true for client-initiated Makera binary transfer starts.
// Note: 0xD1/0xE1/0xF1/0xF6 are initiated by firmware (RemoteTransfer/Player), not host clients.
func IsTransferStartType(ptype byte) bool {
	return ptype == PTypeFileStart
}

// IsTransferEndType returns true for Makera frame types that terminate a file transfer session.
func IsTransferEndType(ptype byte) bool {
	return ptype == PTypeFileEnd || ptype == PTypeFileCan
}
