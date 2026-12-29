package protocol

import (
	"bytes"
	"strings"
)

// WireProtocol identifies the active wire framing for a Carvera connection.
type WireProtocol string

const (
	ProtoMakera   WireProtocol = "makera"
	ProtoSmoothie WireProtocol = "smoothie"
)

var frameHeaderBytes = []byte{FrameHeaderHi, FrameHeaderLo}

// Session owns the active wire protocol encoder/decoder and handles mid-session switches.
type Session struct {
	name           WireProtocol
	decoder        *FrameDecoder
	normalInfoLine []byte
	smoothieLine   []byte
}

func NewSession(name WireProtocol) *Session {
	if name != ProtoSmoothie {
		name = ProtoMakera
	}
	return &Session{
		name:    name,
		decoder: NewFrameDecoder(),
	}
}

func (s *Session) Name() WireProtocol { return s.name }

func (s *Session) UsesFramedTransfer() bool { return s.name == ProtoMakera }

func (s *Session) Select(name WireProtocol) {
	if s.name == name {
		return
	}
	s.name = name
	s.ResetParser()
}

func (s *Session) ResetParser() {
	s.decoder.Reset()
	s.normalInfoLine = s.normalInfoLine[:0]
	s.smoothieLine = s.smoothieLine[:0]
}

// EncodeCommand encodes one or more text commands.
// For Makera, each line becomes its own CTRL_MULTI frame WITHOUT trailing '\n'
// (trailing '\n' breaks strtol-based firmware parsers!).
func (s *Session) EncodeCommand(cmd string) []byte {
	normalized := strings.ReplaceAll(strings.ReplaceAll(cmd, "\r\n", "\n"), "\r", "\n")
	if s.name == ProtoSmoothie {
		if !strings.HasSuffix(normalized, "\n") {
			normalized += "\n"
		}
		return []byte(normalized)
	}
	var out []byte
	for _, line := range strings.Split(normalized, "\n") {
		if line != "" {
			out = append(out, BuildFrame(PTypeCtrlMulti, []byte(line))...)
		}
	}
	return out
}

// EncodeRealtime encodes a single realtime byte ('?', '!', '~', 0x18).
func (s *Session) EncodeRealtime(b byte) []byte {
	if s.name == ProtoSmoothie {
		return []byte{b}
	}
	return BuildFrame(PTypeCtrlSingle, []byte{b})
}

// EncodeFileCommand encodes an upload/download initiation command (MUST end with '\n').
func (s *Session) EncodeFileCommand(cmd string) []byte {
	if !strings.HasSuffix(cmd, "\n") {
		cmd += "\n"
	}
	if s.name == ProtoSmoothie {
		return []byte(cmd)
	}
	return BuildFrame(PTypeFileStart, []byte(cmd))
}

func isFileTransferType(ptype byte) bool {
	switch ptype {
	case PTypeFileStart, PTypeFileMD5, PTypeFileView, PTypeFileData, PTypeFileEnd, PTypeFileCan, PTypeFileRetry:
		return true
	}
	return false
}

// Feed parses raw incoming bytes into logical messages.
func (s *Session) Feed(data []byte, allowWireSwitch bool) []ParsedMessage {
	if allowWireSwitch && s.name != ProtoMakera && bytes.Contains(data, frameHeaderBytes) {
		s.Select(ProtoMakera)
	}
	if s.name == ProtoSmoothie {
		var msgs []ParsedMessage
		for _, b := range data {
			if b == '\n' {
				line := strings.TrimRight(string(s.smoothieLine), "\r\n")
				s.smoothieLine = s.smoothieLine[:0]
				if line != "" {
					msgs = append(msgs, ParsedMessage{Kind: MessageLine, Text: line})
				}
			} else {
				s.smoothieLine = append(s.smoothieLine, b)
			}
		}
		return msgs
	}

	var msgs []ParsedMessage
	for _, f := range s.decoder.Feed(data) {
		if isFileTransferType(f.Type) {
			continue
		}
		switch f.Type {
		case PTypeLoadFinish:
			msgs = append(msgs, ParsedMessage{Kind: MessageLoadEOF})
		case PTypeLoadError:
			msgs = append(msgs, ParsedMessage{Kind: MessageLoadError})
		case PTypeNormalInfo:
			for _, b := range f.Payload {
				if b == '\n' {
					line := strings.TrimRight(string(s.normalInfoLine), "\r\n")
					s.normalInfoLine = s.normalInfoLine[:0]
					msgs = append(msgs, ParsedMessage{Kind: MessageLine, Text: line})
				} else {
					s.normalInfoLine = append(s.normalInfoLine, b)
				}
			}
		case PTypeLoadInfo:
			text := strings.TrimRight(string(f.Payload), "\r\n")
			if text != "" {
				msgs = append(msgs, ParsedMessage{Kind: MessageLoadChunk, Text: text})
			}
		default:
			text := strings.TrimRight(string(f.Payload), "\r\n")
			if text != "" {
				msgs = append(msgs, ParsedMessage{Kind: MessageLine, Text: text})
			}
		}
	}
	if allowWireSwitch {
		for _, m := range msgs {
			lower := strings.ToLower(m.Text)
			if strings.Contains(lower, "makera communication protocol") ||
				strings.Contains(lower, "current communication protocol: makera") {
				s.Select(ProtoMakera)
			} else if strings.Contains(lower, "smoothie communication protocol") ||
				strings.Contains(lower, "current communication protocol: smoothie") {
				s.Select(ProtoSmoothie)
			}
		}
	}
	return msgs
}
