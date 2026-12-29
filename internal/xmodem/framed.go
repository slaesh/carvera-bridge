package xmodem

import (
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/slaesh/carvera-bridge/internal/protocol"
)

const (
	// Safe chunk size for serial & TCP Makera framed transfers (Player.cpp accepts up to 8192).
	// Using 512 avoids overwhelming non-DMA UART2 RX buffers during the initial upload.
	defaultUploadChunkSize = 512
)

var (
	ErrCanceled    = errors.New("xmodem transfer canceled")
	ErrTimeout     = errors.New("xmodem timeout")
	ErrMD5Invalid  = errors.New("xmodem md5 mismatch")
	ErrNotModified = errors.New("remote file matches cached md5")
)

type IO interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	SetReadDeadline(t time.Time) error
}

// frameReader preserves decoded frames when multiple Makera frames arrive in one Read call.
type frameReader struct {
	rw      IO
	dec     *protocol.FrameDecoder
	pending []protocol.Frame
	buf     []byte
}

func newFrameReader(rw IO) *frameReader {
	return &frameReader{
		rw:  rw,
		dec: protocol.NewFrameDecoder(),
		buf: make([]byte, 8192),
	}
}

func (fr *frameReader) next(timeout time.Duration) (protocol.Frame, error) {
	deadline := time.Now().Add(timeout)
	for {
		if len(fr.pending) > 0 {
			f := fr.pending[0]
			fr.pending = fr.pending[1:]
			return f, nil
		}
		if err := fr.rw.SetReadDeadline(deadline); err != nil {
			return protocol.Frame{}, err
		}
		n, err := fr.rw.Read(fr.buf)
		if n > 0 {
			for _, f := range fr.dec.Feed(fr.buf[:n]) {
				switch f.Type {
				case protocol.PTypeFileMD5, protocol.PTypeFileData, protocol.PTypeFileEnd, protocol.PTypeFileCan, protocol.PTypeFileRetry, protocol.PTypeFileView:
					fr.pending = append(fr.pending, f)
				}
			}
			if len(fr.pending) > 0 {
				continue
			}
		}
		if err != nil {
			return protocol.Frame{}, err
		}
		if time.Now().After(deadline) {
			return protocol.Frame{}, ErrTimeout
		}
	}
}

// SendFramed sends a byte slice using Makera's framed file upload protocol
// (verified against Carvera_Community_Firmware Player.cpp):
//  1. Host -> PTYPE_FILE_MD5 (32-byte ASCII hex MD5)
//  2. FW   -> PTYPE_FILE_VIEW
//  3. Host -> PTYPE_FILE_VIEW (totalPackets: u32 BE | packetSize: u16 BE)
//  4. FW   -> PTYPE_FILE_DATA (seq=1: u32 BE)
//  5. Loop Host -> PTYPE_FILE_DATA (seq: u32 BE | chunk), FW -> next seq or PTYPE_FILE_END.
func SendFramed(rw IO, data []byte, onProgress func(sent, total int)) (string, error) {
	sum := md5.Sum(data)
	md5Hex := hex.EncodeToString(sum[:])

	fr := newFrameReader(rw)

	// Step 1: Wait for PTYPE_FILE_VIEW (skip duplicate/proactive PTYPE_FILE_MD5 frames)
	var f protocol.Frame
	viewDeadline := time.Now().Add(8 * time.Second)
	for {
		if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, []byte(md5Hex))); err != nil {
			return "", err
		}
		var err error
		f, err = fr.next(3 * time.Second)
		if err != nil {
			if time.Now().After(viewDeadline) {
				return "", fmt.Errorf("await PTYPE_FILE_VIEW: %w", err)
			}
			continue
		}
		if f.Type == protocol.PTypeFileCan {
			return "", ErrCanceled
		}
		if f.Type == protocol.PTypeFileView {
			break
		}
	}

	// Step 3: Send packet count & packet size
	total := len(data)
	pktSize := defaultUploadChunkSize
	totalPackets := (total + pktSize - 1) / pktSize
	if totalPackets == 0 {
		totalPackets = 1
	}
	var view [6]byte
	binary.BigEndian.PutUint32(view[0:4], uint32(totalPackets))
	binary.BigEndian.PutUint16(view[4:6], uint16(pktSize))
	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileView, view[:])); err != nil {
		return "", err
	}

	// Step 4: Firmware requests seq = 1
	var err error
	f, err = fr.next(8 * time.Second)
	if err != nil {
		return "", fmt.Errorf("await initial PTYPE_FILE_DATA seq: %w", err)
	}
	if f.Type == protocol.PTypeFileCan {
		return "", ErrCanceled
	}
	if f.Type != protocol.PTypeFileData || len(f.Payload) < 4 {
		return "", fmt.Errorf("expected PTYPE_FILE_DATA seq request, got 0x%02X len=%d", f.Type, len(f.Payload))
	}

	expectedSeq := binary.BigEndian.Uint32(f.Payload[0:4])
	for {
		if expectedSeq == 0 || int(expectedSeq) > totalPackets {
			return "", fmt.Errorf("invalid requested sequence %d (total=%d)", expectedSeq, totalPackets)
		}
		start := int(expectedSeq-1) * pktSize
		end := start + pktSize
		if end > total {
			end = total
		}
		chunk := data[start:end]
		payload := make([]byte, 4+len(chunk))
		binary.BigEndian.PutUint32(payload[0:4], expectedSeq)
		copy(payload[4:], chunk)

		var resp protocol.Frame
		var sendErr error
		for retry := 0; retry < 12; retry++ {
			if _, sendErr = rw.Write(protocol.BuildFrame(protocol.PTypeFileData, payload)); sendErr != nil {
				return "", sendErr
			}
			resp, sendErr = fr.next(8 * time.Second)
			if sendErr != nil {
				continue
			}
			if resp.Type == protocol.PTypeFileRetry {
				sendErr = errors.New("firmware requested retry (0xB6)")
				continue
			}
			break
		}
		if sendErr != nil {
			_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
			return "", fmt.Errorf("xmodem send seq %d/%d failed: %w", expectedSeq, totalPackets, sendErr)
		}
		if resp.Type == protocol.PTypeFileCan {
			return "", ErrCanceled
		}
		if resp.Type == protocol.PTypeFileEnd {
			if onProgress != nil {
				onProgress(total, total)
			}
			return md5Hex, nil
		}
		if resp.Type == protocol.PTypeFileData && len(resp.Payload) >= 4 {
			nextSeq := binary.BigEndian.Uint32(resp.Payload[0:4])
			if onProgress != nil && nextSeq > expectedSeq {
				sent := end
				if sent > total {
					sent = total
				}
				onProgress(sent, total)
			}
			expectedSeq = nextSeq
			continue
		}
		_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
		return "", fmt.Errorf("unexpected response 0x%02X during upload seq %d", resp.Type, expectedSeq)
	}
}

// RecvFramed receives a file using Makera's framed file download protocol.
func RecvFramed(rw IO, dst io.Writer, onProgress func(received int)) (int, string, error) {
	return RecvFramedIfModified(rw, dst, "", onProgress)
}

// RecvFramedIfModified receives a file using Makera's framed file download protocol
// (verified against Carvera_Community_Firmware Player.cpp):
//  1. Host -> PTYPE_FILE_MD5 (empty)  -> FW replies 32+ byte MD5
//     If ifMatchMD5 is non-empty and matches, host immediately sends PTYPE_FILE_CAN and returns ErrNotModified.
//  2. Host -> PTYPE_FILE_VIEW (empty) -> FW replies totalPackets(u32 BE) | packetSize(u16 BE)
//  3. Loop seq=1..totalPackets: Host -> PTYPE_FILE_DATA(seq u32 BE) -> FW replies (seq u32 BE | data)
//  4. Host -> PTYPE_FILE_END (empty)  -> FW replies PTYPE_FILE_END.
func RecvFramedIfModified(rw IO, dst io.Writer, ifMatchMD5 string, onProgress func(received int)) (int, string, error) {
	fr := newFrameReader(rw)

	// Step 1: Request MD5 (may take a moment if firmware computes it on-the-fly)
	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileMD5, nil)); err != nil {
		return 0, "", err
	}
	md5Frame, err := fr.next(25 * time.Second)
	if err != nil {
		_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
		return 0, "", fmt.Errorf("await PTYPE_FILE_MD5: %w", err)
	}
	if md5Frame.Type == protocol.PTypeFileCan {
		return 0, "", ErrCanceled
	}
	expectedMD5 := ""
	if md5Frame.Type == protocol.PTypeFileMD5 {
		raw := string(md5Frame.Payload)
		if idx := strings.IndexByte(raw, 0); idx >= 0 {
			raw = raw[:idx]
		}
		raw = strings.TrimSpace(raw)
		if len(raw) >= 32 {
			expectedMD5 = strings.ToLower(raw[:32])
		}
	}
	if ifMatchMD5 != "" && expectedMD5 != "" && strings.EqualFold(expectedMD5, strings.TrimSpace(ifMatchMD5)) {
		_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
		return 0, expectedMD5, ErrNotModified
	}

	// Step 2: Request totalPackets & packetSize (skip any extra PTYPE_FILE_MD5 frames)
	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileView, nil)); err != nil {
		return 0, "", err
	}
	var viewFrame protocol.Frame
	viewDeadline := time.Now().Add(10 * time.Second)
	for {
		var err error
		viewFrame, err = fr.next(3 * time.Second)
		if err != nil {
			if time.Now().After(viewDeadline) {
				_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
				return 0, "", fmt.Errorf("await PTYPE_FILE_VIEW: %w", err)
			}
			continue
		}
		if viewFrame.Type == protocol.PTypeFileCan {
			return 0, "", ErrCanceled
		}
		if viewFrame.Type == protocol.PTypeFileMD5 {
			continue
		}
		if viewFrame.Type == protocol.PTypeFileView && len(viewFrame.Payload) >= 6 {
			break
		}
		_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
		return 0, "", fmt.Errorf("expected PTYPE_FILE_VIEW (6B), got 0x%02X len=%d", viewFrame.Type, len(viewFrame.Payload))
	}
	totalPackets := binary.BigEndian.Uint32(viewFrame.Payload[0:4])

	// Step 3: Pull packets 1..totalPackets
	h := md5.New()
	received := 0
	var seqBuf [4]byte
	for seq := uint32(1); seq <= totalPackets; seq++ {
		binary.BigEndian.PutUint32(seqBuf[0:4], seq)
		var resp protocol.Frame
		var recvErr error
		for retry := 0; retry < 8; retry++ {
			if retry == 0 {
				if _, recvErr = rw.Write(protocol.BuildFrame(protocol.PTypeFileData, seqBuf[:])); recvErr != nil {
					return received, "", recvErr
				}
			} else {
				if _, recvErr = rw.Write(protocol.BuildFrame(protocol.PTypeFileRetry, nil)); recvErr != nil {
					return received, "", recvErr
				}
			}
			resp, recvErr = fr.next(8 * time.Second)
			if recvErr != nil {
				continue
			}
			if resp.Type == protocol.PTypeFileCan {
				return received, "", ErrCanceled
			}
			if resp.Type == protocol.PTypeFileData && len(resp.Payload) >= 4 && binary.BigEndian.Uint32(resp.Payload[0:4]) == seq {
				break
			}
			recvErr = fmt.Errorf("unexpected response 0x%02X for seq %d", resp.Type, seq)
		}
		if recvErr != nil {
			_, _ = rw.Write(protocol.BuildFrame(protocol.PTypeFileCan, nil))
			return received, "", fmt.Errorf("download seq %d/%d failed: %w", seq, totalPackets, recvErr)
		}
		chunk := resp.Payload[4:]
		if _, err := dst.Write(chunk); err != nil {
			return received, "", err
		}
		_, _ = h.Write(chunk)
		received += len(chunk)
		if onProgress != nil {
			onProgress(received)
		}
	}

	// Step 4: Send PTYPE_FILE_END
	if _, err := rw.Write(protocol.BuildFrame(protocol.PTypeFileEnd, nil)); err != nil {
		return received, "", err
	}
	_, _ = fr.next(5 * time.Second)

	actualMD5 := hex.EncodeToString(h.Sum(nil))
	if expectedMD5 != "" && expectedMD5 != actualMD5 {
		return received, actualMD5, fmt.Errorf("%w (expected=%s actual=%s bytes=%d)", ErrMD5Invalid, expectedMD5, actualMD5, received)
	}
	return received, actualMD5, nil
}
